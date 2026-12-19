package logging

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestBatchStream(t *testing.T) {
	var out bytes.Buffer
	b := New(false, &out).Batch("[test] Scan", 0)
	b.Begin("a")
	b.Warnings++
	b.End(nil)
	b.Begin("b")
	b.Errors++
	b.Fail()
	b.Begin("c")
	b.Skip()
	b.Begin("d\nextra")
	b.End(context.Canceled)
	b.CompleteStream()

	const counts = "warnings=1 errors=2 successes=1 failures=1 skipped=1"
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 9 || lines[6] != "[test] Scan [4/unknown] processing \"d\\nextra\" · "+counts ||
		lines[7] != "[test] Scan [4/unknown] cancelled \"d\\nextra\" · "+counts ||
		lines[8] != "[test] Scan [3/3] · "+counts {
		t.Fatalf("stream progress:\n%s", out.String())
	}
}
