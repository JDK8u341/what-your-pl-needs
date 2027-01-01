package jobqx

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/walx"
)

func init() {
	_ = bitpackx.NewLSBWriter
}

// JobState enumerates the lifecycle states of a queued job.
type JobState string

const (
	StateReady   JobState = "ready"
	StateDelayed JobState = "delayed"
	StateLeased  JobState = "leased"
	StateAcked   JobState = "acked"
	StateDLQ     JobState = "dlq"
)

// Job represents a persistent queued job and its lease metadata.
type Job struct {
	ID             string
	Queue          string
	PayloadJSON    string
	Priority       int64
	Seq            uint64
	State          JobState
	RunAtMs        int64
	LeaseMs        int64
	LeaseUntilMs   int64
	LeaseToken     string
	WorkerID       string
	Attempts       int
	MaxRetries     int
	BackoffBaseMs  int64
	IdempotencyKey string
	LastError      string
	TimerGen       uint64
}

// Lease represents an active lease handed to a worker.
type Lease struct {
	JobID        string
	LeaseToken   string
	PayloadJSON  string
	Attempt      int
	LeaseUntilMs int64
}

// QueueStats summarizes job counts by state for a queue.
type QueueStats struct {
	Queue   string
	Ready   int
	Delayed int
	Leased  int
	Acked   int
	DLQ     int
}

type readyItem struct {
	priority int64
	seq      uint64
	jobID    string
}

type readyMinHeap []readyItem

func (h readyMinHeap) less(i, j int) bool {
	if h[i].priority != h[j].priority {
		return h[i].priority > h[j].priority // higher priority first
	}
	return h[i].seq < h[j].seq
}

func (h *readyMinHeap) push(x readyItem) {
	*h = append(*h, x)
	i := len(*h) - 1
	for i > 0 {
		p := (i - 1) / 2
		if !h.less(i, p) {
			break
		}
		(*h)[i], (*h)[p] = (*h)[p], (*h)[i]
		i = p
	}
}

func (h *readyMinHeap) pop() (readyItem, bool) {
	n := len(*h)
	if n == 0 {
		return readyItem{}, false
	}
	top := (*h)[0]
	(*h)[0] = (*h)[n-1]
	*h = (*h)[:n-1]
	n--
	i := 0
	for {
		l := 2*i + 1
		if l >= n {
			break
		}
		best := l
		r := l + 1
		if r < n && h.less(r, l) {
			best = r
		}
		if !h.less(best, i) {
			break
		}
		(*h)[i], (*h)[best] = (*h)[best], (*h)[i]
		i = best
	}
	return top, true
}

type timerItem struct {
	deadlineMs int64
	seq        uint64
	jobID      string
	gen        uint64
}

type timerMinHeap []timerItem

func (h timerMinHeap) less(i, j int) bool {
	if h[i].deadlineMs != h[j].deadlineMs {
		return h[i].deadlineMs < h[j].deadlineMs
	}
	return h[i].seq < h[j].seq
}

func (h *timerMinHeap) push(x timerItem) {
	*h = append(*h, x)
	i := len(*h) - 1
	for i > 0 {
		p := (i - 1) / 2
		if !h.less(i, p) {
			break
		}
		(*h)[i], (*h)[p] = (*h)[p], (*h)[i]
		i = p
	}
}

func (h *timerMinHeap) peek() (timerItem, bool) {
	if len(*h) == 0 {
		return timerItem{}, false
	}
	return (*h)[0], true
}

func (h *timerMinHeap) pop() (timerItem, bool) {
	n := len(*h)
	if n == 0 {
		return timerItem{}, false
	}
	top := (*h)[0]
	(*h)[0] = (*h)[n-1]
	*h = (*h)[:n-1]
	n--
	i := 0
	for {
		l := 2*i + 1
		if l >= n {
			break
		}
		best := l
		r := l + 1
		if r < n && h.less(r, l) {
			best = r
		}
		if !h.less(best, i) {
			break
		}
		(*h)[i], (*h)[best] = (*h)[best], (*h)[i]
		i = best
	}
	return top, true
}

// Scheduler holds dual binary min-heaps (priority ready heap + deadline timer heap) per queue.
type Scheduler struct {
	readyByQueue *mapx.Map[string, *readyMinHeap]
	timers       timerMinHeap
}

func NewScheduler() *Scheduler {
	return &Scheduler{
		readyByQueue: mapx.NewStringMap[*readyMinHeap](),
	}
}

func (s *Scheduler) PushReady(job *Job) {
	h, ok := s.readyByQueue.Get(job.Queue)
	if !ok {
		nh := make(readyMinHeap, 0, 8)
		h = &nh
		s.readyByQueue.Put(job.Queue, h)
	}
	h.push(readyItem{priority: job.Priority, seq: job.Seq, jobID: job.ID})
}

func (s *Scheduler) PushTimer(job *Job, deadlineMs int64) {
	s.timers.push(timerItem{
		deadlineMs: deadlineMs,
		seq:        job.Seq,
		jobID:      job.ID,
		gen:        job.TimerGen,
	})
}

func (s *Scheduler) PopReady(queue string, jobs *mapx.Map[string, *Job]) (*Job, bool) {
	h, ok := s.readyByQueue.Get(queue)
	if !ok {
		return nil, false
	}
	for {
		it, has := h.pop()
		if !has {
			return nil, false
		}
		j, okJ := jobs.Get(it.jobID)
		if okJ && j.State == StateReady && j.Queue == queue {
			return j, true
		}
	}
}

func (s *Scheduler) NextTimerDeadline() (int64, bool) {
	it, ok := s.timers.peek()
	if !ok {
		return 0, false
	}
	return it.deadlineMs, true
}

// Broker is the persistent lease-based job queue engine.
type Broker struct {
	mu           sync.Mutex
	dataDir      string
	wal          *walx.DB
	virtualClock bool
	startMono    time.Time
	virtualNowMs int64

	uuidGen *logx.UUIDv7Generator
	nextSeq uint64
	jobs    *mapx.Map[string, *Job]
	idemp   *mapx.Map[string, string] // "queue\x00key" -> jobID
	sched   *Scheduler

	wakeCh    chan struct{}
	stopCh    chan struct{}
	doneCh    chan struct{}
	httpSrv   *http1x.Server
	closeOnce sync.Once
}

func encodeJobJSON(j *Job) ([]byte, error) {
	obj := jsonx.ObjectVal()
	obj.ObjSet("id", jsonx.StringVal(j.ID))
	obj.ObjSet("queue", jsonx.StringVal(j.Queue))
	obj.ObjSet("payload_json", jsonx.StringVal(j.PayloadJSON))
	obj.ObjSet("priority", jsonx.IntVal(j.Priority))
	obj.ObjSet("seq", jsonx.UintVal(j.Seq))
	obj.ObjSet("state", jsonx.StringVal(string(j.State)))
	obj.ObjSet("run_at_ms", jsonx.IntVal(j.RunAtMs))
	obj.ObjSet("lease_ms", jsonx.IntVal(j.LeaseMs))
	obj.ObjSet("lease_until_ms", jsonx.IntVal(j.LeaseUntilMs))
	obj.ObjSet("lease_token", jsonx.StringVal(j.LeaseToken))
	obj.ObjSet("worker_id", jsonx.StringVal(j.WorkerID))
	obj.ObjSet("attempts", jsonx.IntVal(int64(j.Attempts)))
	obj.ObjSet("max_retries", jsonx.IntVal(int64(j.MaxRetries)))
	obj.ObjSet("backoff_base_ms", jsonx.IntVal(j.BackoffBaseMs))
	obj.ObjSet("idempotency_key", jsonx.StringVal(j.IdempotencyKey))
	obj.ObjSet("last_error", jsonx.StringVal(j.LastError))
	obj.ObjSet("timer_gen", jsonx.UintVal(j.TimerGen))
	return jsonx.EncodeCanonicalJCS(obj)
}

func decodeJobJSON(raw []byte) (*Job, error) {
	v, err := jsonx.Parse(raw, jsonx.DefaultMaxDepth)
	if err != nil || v.Kind != jsonx.KindObject {
		return nil, errors.New("jobqx: invalid persisted job json")
	}
	getStr := func(k string) string {
		if f, ok := v.ObjGet(k); ok && f.Kind == jsonx.KindString {
			return f.Str
		}
		return ""
	}
	getI64 := func(k string) int64 {
		if f, ok := v.ObjGet(k); ok && f.Kind == jsonx.KindNumber {
			n, _ := coreio.ParseInt64(f.NumRaw)
			return n
		}
		return 0
	}
	getU64 := func(k string) uint64 {
		if f, ok := v.ObjGet(k); ok && f.Kind == jsonx.KindNumber {
			n, _ := coreio.ParseUint64(f.NumRaw)
			return n
		}
		return 0
	}
	return &Job{
		ID:             getStr("id"),
		Queue:          getStr("queue"),
		PayloadJSON:    getStr("payload_json"),
		Priority:       getI64("priority"),
		Seq:            getU64("seq"),
		State:          JobState(getStr("state")),
		RunAtMs:        getI64("run_at_ms"),
		LeaseMs:        getI64("lease_ms"),
		LeaseUntilMs:   getI64("lease_until_ms"),
		LeaseToken:     getStr("lease_token"),
		WorkerID:       getStr("worker_id"),
		Attempts:       int(getI64("attempts")),
		MaxRetries:     int(getI64("max_retries")),
		BackoffBaseMs:  getI64("backoff_base_ms"),
		IdempotencyKey: getStr("idempotency_key"),
		LastError:      getStr("last_error"),
		TimerGen:       getU64("timer_gen"),
	}, nil
}

// OpenBroker opens or recovers a persistent Broker in dataDir.
func OpenBroker(dataDir string, virtualClock bool) (*Broker, error) {
	if dataDir == "" {
		return nil, errors.New("jobqx: empty dataDir")
	}
	walDir := filepath.Join(dataDir, "wal")
	db, err := walx.Open(walDir, walx.Options{MaxSegBytes: 4 * 1024 * 1024})
	if err != nil {
		return nil, err
	}

	b := &Broker{
		dataDir:      dataDir,
		wal:          db,
		virtualClock: virtualClock,
		startMono:    time.Now(),
		uuidGen:      logx.NewUUIDv7Generator(logx.SystemClock{}, logx.SystemEntropy{}),
		jobs:         mapx.NewStringMap[*Job](),
		idemp:        mapx.NewStringMap[string](),
		sched:        NewScheduler(),
		wakeCh:       make(chan struct{}, 1),
		stopCh:       make(chan struct{}),
		doneCh:       make(chan struct{}),
	}

	if err := b.recoverFromWAL(); err != nil {
		_ = db.Close()
		return nil, err
	}

	b.httpSrv = http1x.NewServer(b, http1x.ServerConfig{
		MaxHeaderBytes: http1x.DefaultMaxHeaderBytes,
		ReadTimeout:    15 * time.Second,
	})

	if !virtualClock {
		go b.runTimerLoop()
	} else {
		close(b.doneCh)
	}
	return b, nil
}

func (b *Broker) nowMsLocked() int64 {
	if b.virtualClock {
		return b.virtualNowMs
	}
	return time.Since(b.startMono).Milliseconds()
}

func (b *Broker) recoverFromWAL() error {
	if clkBytes, err := b.wal.Get("meta:vclock"); err == nil {
		if v, ok := coreio.ParseInt64(string(clkBytes)); ok && v >= 0 {
			b.virtualNowMs = v
		}
	}
	entries, err := b.wal.ScanPrefix("job:")
	if err != nil {
		return err
	}
	for _, ent := range entries {
		j, derr := decodeJobJSON(ent.Value)
		if derr != nil || j.ID == "" {
			continue
		}
		if j.Seq > b.nextSeq {
			b.nextSeq = j.Seq
		}
		b.jobs.Put(j.ID, j)
		if j.IdempotencyKey != "" {
			b.idemp.Put(j.Queue+"\x00"+j.IdempotencyKey, j.ID)
		}
		switch j.State {
		case StateReady:
			b.sched.PushReady(j)
		case StateDelayed:
			b.sched.PushTimer(j, j.RunAtMs)
		case StateLeased:
			b.sched.PushTimer(j, j.LeaseUntilMs)
		}
	}
	return nil
}

func (b *Broker) persistJobLocked(j *Job, doSync bool) error {
	enc, err := encodeJobJSON(j)
	if err != nil {
		return err
	}
	return b.wal.Put("job:"+j.ID, enc, doSync)
}

func (b *Broker) signalTimerWake() {
	select {
	case b.wakeCh <- struct{}{}:
	default:
	}
}

func (b *Broker) runTimerLoop() {
	defer close(b.doneCh)
	for {
		b.mu.Lock()
		now := b.nowMsLocked()
		_, _ = b.sweepTimersLocked(now)
		nextAt, hasNext := b.sched.NextTimerDeadline()
		b.mu.Unlock()

		var waitDur time.Duration
		if hasNext {
			diff := nextAt - now
			if diff <= 0 {
				continue
			}
			waitDur = time.Duration(diff) * time.Millisecond
		} else {
			waitDur = 5 * time.Second
		}
		t := time.NewTimer(waitDur)
		select {
		case <-b.stopCh:
			t.Stop()
			return
		case <-b.wakeCh:
			t.Stop()
		case <-t.C:
		}
	}
}

func (b *Broker) sweepTimersLocked(nowMs int64) (expiredCount int, promotedCount int) {
	dirty := false
	for {
		top, ok := b.sched.timers.peek()
		if !ok || top.deadlineMs > nowMs {
			break
		}
		b.sched.timers.pop()
		j, okJ := b.jobs.Get(top.jobID)
		if !okJ || top.gen != j.TimerGen {
			continue
		}
		switch j.State {
		case StateDelayed:
			j.State = StateReady
			j.TimerGen++
			b.sched.PushReady(j)
			_ = b.persistJobLocked(j, false)
			promotedCount++
			dirty = true
		case StateLeased:
			j.Attempts++
			j.LeaseToken = ""
			j.WorkerID = ""
			j.TimerGen++
			if j.Attempts >= j.MaxRetries {
				j.State = StateDLQ
			} else {
				j.State = StateReady
				b.sched.PushReady(j)
			}
			_ = b.persistJobLocked(j, false)
			expiredCount++
			dirty = true
		}
	}
	if dirty {
		_ = b.wal.Sync()
	}
	return expiredCount, promotedCount
}

// Enqueue adds a new job or returns an existing deduplicated job.
func (b *Broker) Enqueue(queue string, payloadRaw string, priority int64, delayMs, leaseMs int64, maxRetries int, backoffBaseMs int64, idempKey string) (*Job, bool, error) {
	if queue == "" {
		queue = "default"
	}
	if payloadRaw == "" {
		payloadRaw = "null"
	}
	if leaseMs <= 0 {
		leaseMs = 5000
	}
	if maxRetries <= 0 {
		maxRetries = 3
	}
	if backoffBaseMs < 0 {
		backoffBaseMs = 100
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if idempKey != "" {
		ik := queue + "\x00" + idempKey
		if existingID, ok := b.idemp.Get(ik); ok {
			if existing, okJ := b.jobs.Get(existingID); okJ {
				return existing, true, nil
			}
		}
	}

	now := b.nowMsLocked()
	id, _, err := b.uuidGen.Next()
	if err != nil {
		return nil, false, err
	}
	b.nextSeq++
	j := &Job{
		ID:             id,
		Queue:          queue,
		PayloadJSON:    payloadRaw,
		Priority:       priority,
		Seq:            b.nextSeq,
		LeaseMs:        leaseMs,
		MaxRetries:     maxRetries,
		BackoffBaseMs:  backoffBaseMs,
		IdempotencyKey: idempKey,
	}
	if delayMs > 0 {
		j.State = StateDelayed
		j.RunAtMs = now + delayMs
		b.sched.PushTimer(j, j.RunAtMs)
	} else {
		j.State = StateReady
		b.sched.PushReady(j)
	}

	if err := b.persistJobLocked(j, true); err != nil {
		return nil, false, err
	}
	b.jobs.Put(j.ID, j)
	if idempKey != "" {
		b.idemp.Put(queue+"\x00"+idempKey, j.ID)
	}
	if !b.virtualClock {
		b.signalTimerWake()
	}
	return j, false, nil
}

// LeaseNext leases the highest-priority ready job in queue.
func (b *Broker) LeaseNext(queue, workerID string, overrideLeaseMs int64) (*Lease, bool, error) {
	if queue == "" {
		queue = "default"
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.nowMsLocked()
	_, _ = b.sweepTimersLocked(now)

	j, ok := b.sched.PopReady(queue, b.jobs)
	if !ok {
		return nil, false, nil
	}

	tok, _, err := b.uuidGen.Next()
	if err != nil {
		return nil, false, err
	}
	lMs := j.LeaseMs
	if overrideLeaseMs > 0 {
		lMs = overrideLeaseMs
	}
	j.State = StateLeased
	j.LeaseToken = tok
	j.WorkerID = workerID
	j.LeaseUntilMs = now + lMs
	j.TimerGen++
	b.sched.PushTimer(j, j.LeaseUntilMs)

	if err := b.persistJobLocked(j, true); err != nil {
		return nil, false, err
	}
	if !b.virtualClock {
		b.signalTimerWake()
	}
	return &Lease{
		JobID:        j.ID,
		LeaseToken:   j.LeaseToken,
		PayloadJSON:  j.PayloadJSON,
		Attempt:      j.Attempts + 1,
		LeaseUntilMs: j.LeaseUntilMs,
	}, true, nil
}

// Ack marks a leased job completed if leaseToken matches.
func (b *Broker) Ack(jobID, leaseToken string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.nowMsLocked()
	_, _ = b.sweepTimersLocked(now)

	j, ok := b.jobs.Get(jobID)
	if !ok || j.State != StateLeased || j.LeaseToken == "" || j.LeaseToken != leaseToken {
		return false, nil
	}
	j.State = StateAcked
	j.LeaseToken = ""
	j.TimerGen++
	if err := b.persistJobLocked(j, true); err != nil {
		return false, err
	}
	return true, nil
}

// Nack explicitly fails a leased job, scheduling retry backoff or moving to DLQ.
func (b *Broker) Nack(jobID, leaseToken, errMsg string) (state JobState, attempts int, okLease bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	now := b.nowMsLocked()
	_, _ = b.sweepTimersLocked(now)

	j, ok := b.jobs.Get(jobID)
	if !ok || j.State != StateLeased || j.LeaseToken == "" || j.LeaseToken != leaseToken {
		return "", 0, false, nil
	}
	j.Attempts++
	j.LastError = errMsg
	j.LeaseToken = ""
	j.WorkerID = ""
	j.TimerGen++

	if j.Attempts >= j.MaxRetries {
		j.State = StateDLQ
	} else {
		shift := j.Attempts - 1
		if shift > 16 {
			shift = 16
		}
		backoff := j.BackoffBaseMs << uint(shift)
		if backoff > 0 {
			j.State = StateDelayed
			j.RunAtMs = now + backoff
			b.sched.PushTimer(j, j.RunAtMs)
		} else {
			j.State = StateReady
			b.sched.PushReady(j)
		}
	}
	if err := b.persistJobLocked(j, true); err != nil {
		return "", 0, true, err
	}
	if !b.virtualClock {
		b.signalTimerWake()
	}
	return j.State, j.Attempts, true, nil
}

// AdvanceClock advances the virtual clock and sweeps due delayed/leased jobs.
func (b *Broker) AdvanceClock(deltaMs int64) (nowMs int64, expired int, promoted int, err error) {
	if !b.virtualClock {
		return 0, 0, 0, errors.New("jobqx: not in virtual clock mode")
	}
	if deltaMs < 0 {
		return 0, 0, 0, errors.New("jobqx: negative advance")
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	b.virtualNowMs += deltaMs
	nowMs = b.virtualNowMs
	_ = b.wal.Put("meta:vclock", []byte(coreio.FormatIntDecimal(nowMs)), true)
	expired, promoted = b.sweepTimersLocked(nowMs)
	return nowMs, expired, promoted, nil
}

func (b *Broker) GetJob(jobID string) (*Job, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _ = b.sweepTimersLocked(b.nowMsLocked())
	j, ok := b.jobs.Get(jobID)
	if !ok {
		return nil, false
	}
	cp := *j
	return &cp, true
}

func (b *Broker) Stats(queue string) QueueStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _ = b.sweepTimersLocked(b.nowMsLocked())
	st := QueueStats{Queue: queue}
	b.jobs.ForEach(func(_ string, j *Job) {
		if j.Queue != queue {
			return
		}
		switch j.State {
		case StateReady:
			st.Ready++
		case StateDelayed:
			st.Delayed++
		case StateLeased:
			st.Leased++
		case StateAcked:
			st.Acked++
		case StateDLQ:
			st.DLQ++
		}
	})
	return st
}

func (b *Broker) DLQ(queue string) []*Job {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _ = b.sweepTimersLocked(b.nowMsLocked())
	var out []*Job
	b.jobs.ForEach(func(_ string, j *Job) {
		if j.Queue == queue && j.State == StateDLQ {
			cp := *j
			out = append(out, &cp)
		}
	})
	sortx.SortStable(out, func(a, c *Job) int {
		if a.Seq < c.Seq {
			return -1
		}
		if a.Seq > c.Seq {
			return 1
		}
		return 0
	})
	return out
}

func (b *Broker) Serve(ln net.Listener) error {
	return b.httpSrv.Serve(ln)
}

func (b *Broker) Close(grace time.Duration) {
	b.closeOnce.Do(func() {
		close(b.stopCh)
		b.httpSrv.Shutdown(grace)
		<-b.doneCh
		_ = b.wal.Sync()
		_ = b.wal.Close()
	})
}

func writeJSON(w *http1x.ResponseWriter, status int, v *jsonx.Value) {
	b, _ := jsonx.EncodeCanonicalJCS(v)
	w.SetHeader("Content-Type", "application/json")
	_ = w.WriteSimple(status, b)
}

func (b *Broker) ServeHTTP(w *http1x.ResponseWriter, r *http1x.Request) {
	if r.Method == "POST" && r.Path == "/jobs" {
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(400, []byte(`{"error":"invalid json"}`))
			return
		}
		queue := "default"
		if qv, ok := v.ObjGet("queue"); ok && qv.Kind == jsonx.KindString && qv.Str != "" {
			queue = qv.Str
		}
		payloadRaw := "null"
		if pv, ok := v.ObjGet("payload"); ok {
			enc, _ := jsonx.EncodeCanonicalJCS(pv)
			payloadRaw = string(enc)
		}
		var prio int64
		if f, ok := v.ObjGet("priority"); ok && f.Kind == jsonx.KindNumber {
			prio, _ = coreio.ParseInt64(f.NumRaw)
		}
		var delayMs int64
		if f, ok := v.ObjGet("delay_ms"); ok && f.Kind == jsonx.KindNumber {
			delayMs, _ = coreio.ParseInt64(f.NumRaw)
		}
		leaseMs := int64(5000)
		if f, ok := v.ObjGet("lease_ms"); ok && f.Kind == jsonx.KindNumber {
			if l, okL := coreio.ParseInt64(f.NumRaw); okL && l > 0 {
				leaseMs = l
			}
		}
		maxRetries := 3
		if f, ok := v.ObjGet("max_retries"); ok && f.Kind == jsonx.KindNumber {
			if mr, okM := coreio.ParseInt64(f.NumRaw); okM && mr > 0 {
				maxRetries = int(mr)
			}
		}
		backoffBase := int64(100)
		if f, ok := v.ObjGet("backoff_base_ms"); ok && f.Kind == jsonx.KindNumber {
			if bb, okB := coreio.ParseInt64(f.NumRaw); okB && bb >= 0 {
				backoffBase = bb
			}
		}
		idempKey := ""
		if f, ok := v.ObjGet("idempotency_key"); ok && f.Kind == jsonx.KindString {
			idempKey = f.Str
		}

		j, dedup, eerr := b.Enqueue(queue, payloadRaw, prio, delayMs, leaseMs, maxRetries, backoffBase, idempKey)
		if eerr != nil {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(500, []byte(`{"error":"enqueue failed"}`))
			return
		}
		out := jsonx.ObjectVal()
		out.ObjSet("job_id", jsonx.StringVal(j.ID))
		out.ObjSet("state", jsonx.StringVal(string(j.State)))
		out.ObjSet("deduplicated", jsonx.BoolVal(dedup))
		status := 201
		if dedup {
			status = 200
		}
		writeJSON(w, status, out)
		return
	}

	if r.Method == "POST" && r.Path == "/jobs/lease" {
		queue := "default"
		workerID := ""
		var overrideLease int64
		if len(r.Body) > 0 {
			v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
			if err != nil || v.Kind != jsonx.KindObject {
				w.SetHeader("Content-Type", "application/json")
				_ = w.WriteSimple(400, []byte(`{"error":"invalid json"}`))
				return
			}
			if qv, ok := v.ObjGet("queue"); ok && qv.Kind == jsonx.KindString && qv.Str != "" {
				queue = qv.Str
			}
			if wv, ok := v.ObjGet("worker_id"); ok && wv.Kind == jsonx.KindString {
				workerID = wv.Str
			}
			if lv, ok := v.ObjGet("lease_ms"); ok && lv.Kind == jsonx.KindNumber {
				overrideLease, _ = coreio.ParseInt64(lv.NumRaw)
			}
		}
		l, ok, err := b.LeaseNext(queue, workerID, overrideLease)
		if err != nil {
			_ = w.WriteSimple(500, []byte(`{"error":"lease failed"}`))
			return
		}
		if !ok {
			_ = w.WriteSimple(204, nil)
			return
		}
		pv, perr := jsonx.Parse([]byte(l.PayloadJSON), jsonx.DefaultMaxDepth)
		if perr != nil {
			pv = jsonx.Null()
		}
		out := jsonx.ObjectVal()
		out.ObjSet("job_id", jsonx.StringVal(l.JobID))
		out.ObjSet("lease_token", jsonx.StringVal(l.LeaseToken))
		out.ObjSet("payload", pv)
		out.ObjSet("attempt", jsonx.IntVal(int64(l.Attempt)))
		out.ObjSet("lease_until_ms", jsonx.IntVal(l.LeaseUntilMs))
		writeJSON(w, 200, out)
		return
	}

	if r.Method == "POST" && r.Path == "/jobs/ack" {
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"invalid json"}`))
			return
		}
		jid, _ := v.ObjGet("job_id")
		tok, _ := v.ObjGet("lease_token")
		if jid == nil || tok == nil || jid.Kind != jsonx.KindString || tok.Kind != jsonx.KindString {
			_ = w.WriteSimple(400, []byte(`{"error":"missing job_id or lease_token"}`))
			return
		}
		ok, aerr := b.Ack(jid.Str, tok.Str)
		if aerr != nil {
			_ = w.WriteSimple(500, []byte(`{"error":"ack failed"}`))
			return
		}
		if !ok {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(409, []byte(`{"error":"stale_lease"}`))
			return
		}
		out := jsonx.ObjectVal()
		out.ObjSet("ok", jsonx.BoolVal(true))
		writeJSON(w, 200, out)
		return
	}

	if r.Method == "POST" && r.Path == "/jobs/nack" {
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			_ = w.WriteSimple(400, []byte(`{"error":"invalid json"}`))
			return
		}
		jid, _ := v.ObjGet("job_id")
		tok, _ := v.ObjGet("lease_token")
		if jid == nil || tok == nil || jid.Kind != jsonx.KindString || tok.Kind != jsonx.KindString {
			_ = w.WriteSimple(400, []byte(`{"error":"missing job_id or lease_token"}`))
			return
		}
		errMsg := ""
		if ev, ok := v.ObjGet("error"); ok && ev.Kind == jsonx.KindString {
			errMsg = ev.Str
		}
		st, att, okLease, nerr := b.Nack(jid.Str, tok.Str, errMsg)
		if nerr != nil {
			_ = w.WriteSimple(500, []byte(`{"error":"nack failed"}`))
			return
		}
		if !okLease {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(409, []byte(`{"error":"stale_lease"}`))
			return
		}
		out := jsonx.ObjectVal()
		out.ObjSet("state", jsonx.StringVal(string(st)))
		out.ObjSet("attempts", jsonx.IntVal(int64(att)))
		writeJSON(w, 200, out)
		return
	}

	if r.Method == "POST" && r.Path == "/_clock/advance" {
		v, err := jsonx.Parse(r.Body, jsonx.DefaultMaxDepth)
		if err != nil || v.Kind != jsonx.KindObject {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(400, []byte(`{"error":"invalid json"}`))
			return
		}
		mv, ok := v.ObjGet("ms")
		if !ok || mv.Kind != jsonx.KindNumber {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(400, []byte(`{"error":"missing ms"}`))
			return
		}
		ms, okMs := coreio.ParseInt64(mv.NumRaw)
		if !okMs || ms < 0 {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(400, []byte(`{"error":"negative ms"}`))
			return
		}
		nowMs, expired, promoted, aerr := b.AdvanceClock(ms)
		if aerr != nil {
			w.SetHeader("Content-Type", "application/json")
			_ = w.WriteSimple(400, []byte(`{"error":"advance failed"}`))
			return
		}
		out := jsonx.ObjectVal()
		out.ObjSet("now_ms", jsonx.IntVal(nowMs))
		out.ObjSet("expired", jsonx.IntVal(int64(expired)))
		out.ObjSet("promoted", jsonx.IntVal(int64(promoted)))
		writeJSON(w, 200, out)
		return
	}

	if r.Method == "GET" && strings.HasPrefix(r.Path, "/jobs/") {
		jid := strings.TrimPrefix(r.Path, "/jobs/")
		j, ok := b.GetJob(jid)
		if !ok {
			_ = w.WriteSimple(404, []byte(`{"error":"not found"}`))
			return
		}
		pv, err := jsonx.Parse([]byte(j.PayloadJSON), jsonx.DefaultMaxDepth)
		if err != nil {
			pv = jsonx.Null()
		}
		out := jsonx.ObjectVal()
		out.ObjSet("job_id", jsonx.StringVal(j.ID))
		out.ObjSet("queue", jsonx.StringVal(j.Queue))
		out.ObjSet("state", jsonx.StringVal(string(j.State)))
		out.ObjSet("priority", jsonx.IntVal(j.Priority))
		out.ObjSet("attempts", jsonx.IntVal(int64(j.Attempts)))
		out.ObjSet("payload", pv)
		writeJSON(w, 200, out)
		return
	}

	if r.Method == "GET" && strings.HasPrefix(r.Path, "/queues/") {
		rest := strings.TrimPrefix(r.Path, "/queues/")
		if strings.HasSuffix(rest, "/stats") {
			q := strings.TrimSuffix(rest, "/stats")
			st := b.Stats(q)
			out := jsonx.ObjectVal()
			out.ObjSet("queue", jsonx.StringVal(st.Queue))
			out.ObjSet("ready", jsonx.IntVal(int64(st.Ready)))
			out.ObjSet("delayed", jsonx.IntVal(int64(st.Delayed)))
			out.ObjSet("leased", jsonx.IntVal(int64(st.Leased)))
			out.ObjSet("acked", jsonx.IntVal(int64(st.Acked)))
			out.ObjSet("dlq", jsonx.IntVal(int64(st.DLQ)))
			writeJSON(w, 200, out)
			return
		}
		if strings.HasSuffix(rest, "/dlq") {
			q := strings.TrimSuffix(rest, "/dlq")
			dlq := b.DLQ(q)
			arr := make([]*jsonx.Value, len(dlq))
			for i, j := range dlq {
				pv, err := jsonx.Parse([]byte(j.PayloadJSON), jsonx.DefaultMaxDepth)
				if err != nil {
					pv = jsonx.Null()
				}
				jo := jsonx.ObjectVal()
				jo.ObjSet("job_id", jsonx.StringVal(j.ID))
				jo.ObjSet("payload", pv)
				jo.ObjSet("attempts", jsonx.IntVal(int64(j.Attempts)))
				jo.ObjSet("last_error", jsonx.StringVal(j.LastError))
				arr[i] = jo
			}
			out := jsonx.ObjectVal()
			out.ObjSet("jobs", jsonx.ArrayVal(arr))
			writeJSON(w, 200, out)
			return
		}
	}

	_ = w.WriteSimple(404, []byte("Not Found\n"))
}

// CLI runs the lease-jobq command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	listenAddr := ""
	dataDir := ""
	clockMode := "real"

	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--listen":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "lease-jobq: --listen requires value\n")
				return 2
			}
			listenAddr = args[i]
		case "--data-dir":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "lease-jobq: --data-dir requires value\n")
				return 2
			}
			dataDir = args[i]
		case "--clock-mode":
			i++
			if i >= len(args) {
				_, _ = io.WriteString(stderr, "lease-jobq: --clock-mode requires value\n")
				return 2
			}
			clockMode = args[i]
			if clockMode != "real" && clockMode != "virtual" {
				_, _ = io.WriteString(stderr, "lease-jobq: invalid --clock-mode\n")
				return 2
			}
		default:
			_, _ = io.WriteString(stderr, "lease-jobq: unknown flag: "+args[i]+"\n")
			return 2
		}
	}

	if listenAddr == "" || dataDir == "" {
		_, _ = io.WriteString(stderr, "usage: lease-jobq --listen <ADDR> --data-dir <DIR> [--clock-mode real|virtual]\n")
		return 2
	}

	broker, err := OpenBroker(dataDir, clockMode == "virtual")
	if err != nil {
		_, _ = io.WriteString(stderr, "lease-jobq: "+err.Error()+"\n")
		return 1
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		broker.Close(time.Second)
		_, _ = io.WriteString(stderr, "lease-jobq: "+err.Error()+"\n")
		return 1
	}

	_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
	if f, ok := stdout.(*os.File); ok {
		_ = f.Sync()
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- broker.Serve(ln)
	}()

	http1x.WaitGracefulShutdown(stdin, func() {
		broker.Close(1500 * time.Millisecond)
	})

	if serr := <-errCh; serr != nil {
		_, _ = io.WriteString(stderr, "lease-jobq: "+serr.Error()+"\n")
		return 1
	}
	return 0
}
