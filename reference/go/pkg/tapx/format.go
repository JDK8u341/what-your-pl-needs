package tapx

import "github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// WriteSummary emits the exact 11-line key=value summary format specified by #10 tap-check.
func WriteSummary(bw *coreio.BufWriter, s Summary) error {
	lines := [11]string{
		"files=" + coreio.FormatUintDecimal(s.Files) + "\n",
		"total=" + coreio.FormatUintDecimal(s.Total) + "\n",
		"passed=" + coreio.FormatUintDecimal(s.Passed) + "\n",
		"failed=" + coreio.FormatUintDecimal(s.Failed) + "\n",
		"skipped=" + coreio.FormatUintDecimal(s.Skipped) + "\n",
		"todo_fail=" + coreio.FormatUintDecimal(s.TodoFail) + "\n",
		"todo_pass=" + coreio.FormatUintDecimal(s.TodoPass) + "\n",
		"subtests=" + coreio.FormatUintDecimal(s.Subtests) + "\n",
		"plan_ok=" + boolStr(s.PlanOK) + "\n",
		"bailed_out=" + boolStr(s.BailedOut) + "\n",
		"status=" + s.Status() + "\n",
	}
	for i := range lines {
		if err := bw.WriteString(lines[i]); err != nil {
			return err
		}
	}
	return bw.Flush()
}

// WriteJSON emits a valid JSON object containing the exact 11 keys without using encoding/json.
func WriteJSON(bw *coreio.BufWriter, s Summary) error {
	buf := make([]byte, 0, 256)
	buf = append(buf, `{"files":`...)
	buf = coreio.AppendUintDecimal(buf, s.Files)
	buf = append(buf, `,"total":`...)
	buf = coreio.AppendUintDecimal(buf, s.Total)
	buf = append(buf, `,"passed":`...)
	buf = coreio.AppendUintDecimal(buf, s.Passed)
	buf = append(buf, `,"failed":`...)
	buf = coreio.AppendUintDecimal(buf, s.Failed)
	buf = append(buf, `,"skipped":`...)
	buf = coreio.AppendUintDecimal(buf, s.Skipped)
	buf = append(buf, `,"todo_fail":`...)
	buf = coreio.AppendUintDecimal(buf, s.TodoFail)
	buf = append(buf, `,"todo_pass":`...)
	buf = coreio.AppendUintDecimal(buf, s.TodoPass)
	buf = append(buf, `,"subtests":`...)
	buf = coreio.AppendUintDecimal(buf, s.Subtests)
	buf = append(buf, `,"plan_ok":`...)
	buf = append(buf, boolStr(s.PlanOK)...)
	buf = append(buf, `,"bailed_out":`...)
	buf = append(buf, boolStr(s.BailedOut)...)
	buf = append(buf, `,"status":"`...)
	buf = append(buf, s.Status()...)
	buf = append(buf, "\"}\n"...)
	if err := bw.WriteBytes(buf); err != nil {
		return err
	}
	return bw.Flush()
}
