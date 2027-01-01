package phys2dx

import (
	"fmt"
	"math"
	"testing"
	"time"
)

func Test10BoxStackAndElasticAnd1500Bodies(t *testing.T) {
	// 1. 10-layer box stack for 600 steps
	var sb []byte
	sb = append(sb, `{"gravity":[0,-9.81],"dt":0.0166666667,"steps":600,"velocity_iters":12,"position_iters":4,"bodies":[`...)
	sb = append(sb, `{"id":0,"type":"static","shape":"box","w":20,"h":1,"pos":[0,-0.5],"friction":0.6,"restitution":0.0}`...)
	for i := 1; i <= 10; i++ {
		y := float64(i-1)*1.0 + 0.5
		sb = append(sb, fmt.Sprintf(`,{"id":%d,"type":"dynamic","shape":"box","w":1,"h":1,"mass":1,"pos":[0,%g],"friction":0.6,"restitution":0.0}`, i, y)...)
	}
	sb = append(sb, `]}`...)

	w, err := ParseSceneJSON(sb)
	if err != nil {
		t.Fatalf("ParseSceneJSON stack: %v", err)
	}
	for s := 0; s < 600; s++ {
		Step(w, w.Dt)
	}
	botY := w.Bodies[1].Pos.Y
	topX := math.Abs(w.Bodies[10].Pos.X)
	ke, _ := w.ComputeMetrics()
	if botY < 0.48 || topX > 0.1 || ke > 0.1 {
		t.Fatalf("10-box stack unstable: botY=%g topX=%g ke=%g", botY, topX, ke)
	}

	// 2. Elastic collision conservation
	elJSON := `{"gravity":[0,0],"dt":0.01,"bodies":[
		{"id":1,"type":"dynamic","shape":"circle","r":0.5,"mass":1,"pos":[-2,0],"vel":[2,0],"friction":0,"restitution":1},
		{"id":2,"type":"dynamic","shape":"circle","r":0.5,"mass":1,"pos":[2,0],"vel":[-1,0],"friction":0,"restitution":1}
	]}`
	wel, err := ParseSceneJSON([]byte(elJSON))
	if err != nil {
		t.Fatal(err)
	}
	ke0, mom0 := wel.ComputeMetrics()
	for s := 0; s < 300; s++ {
		Step(wel, wel.Dt)
	}
	ke1, mom1 := wel.ComputeMetrics()
	if math.Abs(ke1-ke0) > 1e-3 || mom1.Sub(mom0).Len() > 1e-3 {
		t.Fatalf("elastic conservation failed: ke0=%g ke1=%g mom0=%v mom1=%v", ke0, ke1, mom0, mom1)
	}

	// 3. 1500 bodies broadphase speed
	var b1500 []byte
	b1500 = append(b1500, `{"gravity":[0,-9.81],"dt":0.0166666667,"bodies":[{"id":0,"type":"static","shape":"box","w":200,"h":2,"pos":[0,-1]}`...)
	for i := 1; i <= 1500; i++ {
		x := float64(i%50)*1.2 - 30.0
		y := float64(i/50)*1.2 + 1.0
		b1500 = append(b1500, fmt.Sprintf(`,{"id":%d,"type":"dynamic","shape":"circle","r":0.4,"mass":1,"pos":[%g,%g]}`, i, x, y)...)
	}
	b1500 = append(b1500, `]}`...)
	wBig, err := ParseSceneJSON(b1500)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for s := 0; s < 20; s++ {
		Step(wBig, wBig.Dt)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("1500 bodies 20 steps too slow: %s", time.Since(start))
	}

	if _, err := ExportSVG(w); err != nil {
		t.Fatalf("ExportSVG: %v", err)
	}
}
