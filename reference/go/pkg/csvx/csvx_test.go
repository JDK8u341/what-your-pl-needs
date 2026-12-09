package csvx

import (
	"bytes"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func TestRFC4180MultilineBOMAndTSVRoundtrip(t *testing.T) {
	input := "\xEF\xBB\xBFname,bio,note\r\n" +
		"alice,\"line1\nline2\",\"he said \"\"hi\"\"\"\r\n" +
		"bob,\"tab\there\\slash\",\"crlf\r\ninside\"\n" +
		"carol,,\n"

	r := NewReader(coreio.NewBufReader(strings.NewReader(input)), ',')
	var recs [][]string
	for {
		rec, eof, err := r.NextRecord()
		if err != nil {
			t.Fatalf("NextRecord error: %v", err)
		}
		if eof {
			break
		}
		recs = append(recs, rec)
	}
	if len(recs) != 4 {
		t.Fatalf("got %d rows, want 4", len(recs))
	}
	if recs[0][0] != "name" || recs[1][1] != "line1\nline2" || recs[1][2] != `he said "hi"` ||
		recs[2][1] != "tab\there\\slash" || recs[2][2] != "crlf\r\ninside" || recs[3][2] != "" {
		t.Fatalf("unexpected parsed records: %#v", recs)
	}

	// Round-trip through TSV and back to CSV.
	var tsvBuf bytes.Buffer
	bw := coreio.NewBufWriter(&tsvBuf)
	for _, rec := range recs {
		if err := WriteTSVRecord(bw, rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}

	var csvOut bytes.Buffer
	cw := NewWriter(coreio.NewBufWriter(&csvOut), ',')
	tsvLines := strings.Split(strings.TrimSuffix(tsvBuf.String(), "\n"), "\n")
	for _, line := range tsvLines {
		fields, err := ParseTSVLine([]byte(line))
		if err != nil {
			t.Fatalf("ParseTSVLine(%q): %v", line, err)
		}
		if err := cw.WriteRecord(fields); err != nil {
			t.Fatal(err)
		}
	}
	if err := cw.Flush(); err != nil {
		t.Fatal(err)
	}

	// Re-parse emitted CSV and verify 100% lossless equality.
	r2 := NewReader(coreio.NewBufReader(bytes.NewReader(csvOut.Bytes())), ',')
	for i, want := range recs {
		got, eof, err := r2.NextRecord()
		if err != nil || eof {
			t.Fatalf("row %d: eof=%v err=%v", i, eof, err)
		}
		if len(got) != len(want) {
			t.Fatalf("row %d len %d != %d", i, len(got), len(want))
		}
		for j := range want {
			if got[j] != want[j] {
				t.Fatalf("row %d col %d: got %q, want %q", i, j, got[j], want[j])
			}
		}
	}
}

func TestHashJoinInnerAndLeft(t *testing.T) {
	leftCSV := "id,name\n1,alice\n2,bob\n3,carol\n"
	rightCSV := "id,name,role\n1,A1,admin\n1,A2,editor\n3,C1,viewer\n"

	var innerOut bytes.Buffer
	err := HashJoin(
		NewReader(coreio.NewBufReader(strings.NewReader(leftCSV)), ','),
		NewReader(coreio.NewBufReader(strings.NewReader(rightCSV)), ','),
		NewWriter(coreio.NewBufWriter(&innerOut), ','),
		"id", "inner",
	)
	if err != nil {
		t.Fatal(err)
	}
	wantInner := "id,name,right_name,role\n1,alice,A1,admin\n1,alice,A2,editor\n3,carol,C1,viewer\n"
	if innerOut.String() != wantInner {
		t.Fatalf("inner join got:\n%s\nwant:\n%s", innerOut.String(), wantInner)
	}

	var leftOut bytes.Buffer
	err = HashJoin(
		NewReader(coreio.NewBufReader(strings.NewReader(leftCSV)), ','),
		NewReader(coreio.NewBufReader(strings.NewReader(rightCSV)), ','),
		NewWriter(coreio.NewBufWriter(&leftOut), ','),
		"id", "left",
	)
	if err != nil {
		t.Fatal(err)
	}
	wantLeft := "id,name,right_name,role\n1,alice,A1,admin\n1,alice,A2,editor\n2,bob,,\n3,carol,C1,viewer\n"
	if leftOut.String() != wantLeft {
		t.Fatalf("left join got:\n%s\nwant:\n%s", leftOut.String(), wantLeft)
	}
}

func TestMalformedCSVRejected(t *testing.T) {
	badInputs := []string{
		"\"unclosed",
		"a\"b,c\n",
		"\"a\"b,c\n",
	}
	for _, in := range badInputs {
		r := NewReader(coreio.NewBufReader(strings.NewReader(in)), ',')
		if _, _, err := r.NextRecord(); err == nil {
			t.Fatalf("expected error for malformed CSV %q", in)
		}
	}
}
