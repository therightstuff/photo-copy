package logging

import (
	"context"
	"errors"
	"fmt"
	"strconv"
)

// Batch tracks one sequential phase. Errors count diagnostics, failures count
// unsuccessful files, and skips and cancellations never count as successes.
type Batch struct {
	log                        *Logger
	operation, file            string
	Total                      int
	Succeeded, Failed, Skipped int
	Warnings, Errors           int
}

// Batch starts a phase with a known total, or zero for a streaming source.
func (l *Logger) Batch(operation string, total int) *Batch {
	return &Batch{log: l, operation: operation, Total: total}
}

// Done counts settled items, excluding any currently in flight.
func (b *Batch) Done() int { return b.Succeeded + b.Failed + b.Skipped }

// Counts reports outcomes separately from recoverable diagnostics.
func (b *Batch) Counts() string {
	return fmt.Sprintf("warnings=%d errors=%d successes=%d failures=%d skipped=%d", b.Warnings, b.Errors, b.Succeeded, b.Failed, b.Skipped)
}

// Begin announces the file before any potentially blocking work.
func (b *Batch) Begin(file string) {
	b.Pending(file, "processing")
}

// Step identifies the current work without advancing the completed count.
func (b *Batch) Step(action string) { b.report(b.Done()+1, action) }

// End reports the result after all work for this file, including persistence.
func (b *Batch) End(err error) {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		b.Step("cancelled")
		return
	case err != nil:
		b.Fail()
	default:
		b.Succeeded++
		b.report(b.Done(), "succeeded")
	}
}

// Fail records one failed file and its error.
func (b *Batch) Fail() {
	b.Errors++
	b.Failed++
	b.report(b.Done(), "failed")
}

// Skip accounts for a file that required no work.
func (b *Batch) Skip() {
	b.Skipped++
	b.report(b.Done(), "skipped")
}

// Pending identifies a subprocess event before a final result is available.
func (b *Batch) Pending(file, action string) {
	b.file = file
	b.Step(action)
}

// Report shows a subprocess event using the last confirmed outcome counts.
// A tool that only emits completion events cannot identify the next file.
func (b *Batch) Report(file, action string) {
	b.file = file
	b.report(b.Done(), action)
}

func (b *Batch) report(index int, action string) {
	total := "unknown"
	if b.Total > 0 {
		total = strconv.Itoa(b.Total)
	}
	status := fmt.Sprintf("%s [%d/%s]", b.operation, index, total)
	counts := b.Counts()
	if b.log.OnProgress != nil {
		b.log.OnProgress(status+" "+action, b.file, counts, b.Done(), b.Total)
	}
	b.log.Info("%s %s %q · %s", status, action, b.file, counts)
}

// Run tracks one file through a synchronous operation.
func (b *Batch) Run(file string, work func() error) error {
	b.Begin(file)
	err := work()
	b.End(err)
	return err
}

// CompleteStream reports the exact total once discovery has finished.
func (b *Batch) CompleteStream() {
	b.Total = b.Done()
	b.log.Info("%s [%d/%d] · %s", b.operation, b.Total, b.Total, b.Counts())
}
