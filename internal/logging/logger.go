package logging

import (
	"fmt"
	"io"
	"os"
)

type Logger struct {
	// OnProgress reports status, filename, action and outcome counts separately.
	OnProgress func(status, file, action, counts string, done, total int)
	debug      bool
	writer     io.Writer
}

func New(debug bool, writer io.Writer) *Logger {
	if writer == nil {
		writer = os.Stderr
	}
	return &Logger{debug: debug, writer: writer}
}

func (l *Logger) IsDebug() bool {
	return l.debug
}

func (l *Logger) Debug(format string, args ...any) {
	if !l.debug {
		return
	}
	msg := fmt.Sprintf(format, args...)
	_, _ = fmt.Fprintf(l.writer, "[DEBUG] %s\n", msg)
}

func (l *Logger) Info(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	_, _ = fmt.Fprintf(l.writer, "%s\n", msg)
}

// Warn writes a recoverable problem to the log.
func (l *Logger) Warn(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	_, _ = fmt.Fprintf(l.writer, "WARNING: %s\n", msg)
}

func (l *Logger) Error(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	_, _ = fmt.Fprintf(l.writer, "ERROR: %s\n", msg)
}
