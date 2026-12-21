package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/briandeitte/photo-copy/internal/logging"
	bolt "go.etcd.io/bbolt"
)

// Job reports a workspace operation. Log pages are fetched separately so that
// polling status never transfers a whole import transcript.
type Job struct {
	MigrationWarning *migrationWarning `json:"migrationWarning,omitempty"`
	Request          string            `json:"request,omitempty"`
	Interruption     string            `json:"interruption,omitempty"`
	Remaining        int               `json:"remaining,omitempty"`
	// MigrationBytes is the original size of the full queue for this run.
	MigrationBytes int64 `json:"migrationBytes,omitempty"`
	// MigratingIDs includes the active file and all files still queued.
	MigratingIDs []string         `json:"migratingIds,omitempty"`
	MigratingID  string           `json:"migratingId,omitempty"`
	FileStep     string           `json:"fileStep,omitempty"`
	CurrentFile  string           `json:"currentFile,omitempty"`
	BatchCounts  string           `json:"batchCounts,omitempty"`
	FileProgress string           `json:"fileProgress,omitempty"`
	LastProgress int64            `json:"lastProgress,omitempty"`
	Phase        string           `json:"phase,omitempty"`
	Duplicate    *duplicatePrompt `json:"duplicate,omitempty"`
	ID           string           `json:"id"`
	Kind         string           `json:"kind"`
	Started      time.Time        `json:"started"`
	Running      bool             `json:"running"`
	Done         int              `json:"done"`
	Total        int              `json:"total"`
	Error        string           `json:"error"`
	Cancelled    bool             `json:"cancelled,omitempty"`
	Warnings     int              `json:"warnings,omitempty"`
	Detail       string           `json:"detail,omitempty"`
	Dismissed    bool             `json:"dismissed,omitempty"`
	Pages        int              `json:"pages"`
	HistoryError string           `json:"historyError,omitempty"`
}

func (s *Store) saveJob(j Job) error {
	data, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("activity")).Put([]byte(j.ID), data)
	})
}

func (s *Store) history(latestOnly bool) ([]Job, error) {
	jobs := []Job{}
	err := s.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket([]byte("activity")).Cursor()
		for k, v := c.Last(); k != nil; k, v = c.Prev() {
			var j Job
			if err := json.Unmarshal(v, &j); err != nil {
				return err
			}
			jobs = append(jobs, j)
			if latestOnly {
				break
			}
		}
		return nil
	})
	return jobs, err
}

// The job goroutine is the sole writer. Keep a live tail and persist whole
// lines in batches instead of syncing the database for each extracted file.
type activityWriter struct{ app *App }

const activityLogPageBytes = 32 << 10

func (w activityWriter) Write(p []byte) (int, error) {
	a := w.app
	a.jobMu.Lock()
	defer a.jobMu.Unlock()
	if len(a.logTail) > 0 && len(a.logTail)+len(p) > activityLogPageBytes {
		a.flushLog()
	}
	if len(a.logTail) == 0 {
		a.job.Pages++
	}
	a.logTail = append(a.logTail, p...)
	return len(p), nil
}

func logKey(id string, page int) []byte { return []byte(fmt.Sprintf("%s/%d", id, page)) }

// Caller holds jobMu.
func (a *App) flushLog() {
	if len(a.logTail) == 0 {
		return
	}
	err := a.store.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("activity-log")).Put(logKey(a.job.ID, a.job.Pages), a.logTail)
	})
	if err != nil {
		a.job.HistoryError = "Some log entries could not be saved: " + err.Error()
	}
	a.logTail = nil
}

func (a *App) activityLogger() *logging.Logger {
	log := logging.New(false, io.MultiWriter(activityWriter{a}, os.Stderr))
	log.OnProgress = func(status, file, action, counts string, done, total int) {
		a.jobMu.Lock()
		a.job.FileProgress, a.job.CurrentFile, a.job.BatchCounts = status, file, counts
		a.job.FileStep = action
		a.job.Done, a.job.Total = done, total
		a.job.LastProgress = time.Now().Unix()
		a.jobMu.Unlock()
	}
	return log
}

func (a *App) batchSummary(batch *logging.Batch) {
	a.jobMu.Lock()
	a.job.clearFileProgress()
	a.job.Detail = fmt.Sprintf("%d/%d processed", batch.Done(), batch.Total)
	a.job.BatchCounts = batch.Counts()
	a.jobMu.Unlock()
}

func (j *Job) clearFileProgress() {
	// Only a whole-job batch summary survives completion.
	if j.FileProgress != "" {
		j.BatchCounts = ""
	}
	j.FileProgress, j.CurrentFile, j.FileStep = "", "", ""
}

func (a *App) setPhase(phase string) {
	a.jobMu.Lock()
	a.job.clearFileProgress()
	a.job.BatchCounts = ""
	a.job.Phase = phase
	a.job.Done, a.job.Total = 0, 0
	a.job.LastProgress = time.Now().Unix()
	a.jobMu.Unlock()
	a.activityLogger().Info("[catalog] %s", phase)
}

func (a *App) start(kind string, fn func(context.Context) error) error {
	if !a.gate.TryLock() {
		return fmt.Errorf("another operation is running")
	}
	return a.startLocked(kind, nil, 0, fn)
}

// startLocked transfers ownership of the operation gate to the job.
func (a *App) startLocked(kind string, migratingIDs []string, migrationBytes int64, fn func(context.Context) error) error {
	now := time.Now().UTC()
	a.jobMu.Lock()
	a.job = Job{
		ID: fmt.Sprintf("%020d-%s", now.UnixNano(), revision()), Started: now, Kind: kind, Running: true,
		MigratingIDs: migratingIDs, MigrationBytes: migrationBytes, Total: len(migratingIDs),
	}
	a.jobMu.Unlock()
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		defer a.gate.Unlock()
		log := a.activityLogger()
		log.Info("[catalog] %s started", kind)
		err := fn(a.ctx)
		cancelled := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
		switch {
		case cancelled:
			log.Info("[catalog] %s cancelled", kind)
		case err != nil:
			log.Error("[catalog] %s failed; see Activity for details", kind)
		case a.jobState().Interruption == "pause":
			log.Info("[catalog] Migration paused")
		case a.jobState().Interruption == "stop":
			log.Info("[catalog] Migration stopped")
		case a.jobState().Warnings > 0:
			log.Warn("[catalog] %s completed with warnings", kind)
		default:
			log.Info("[catalog] %s completed successfully", kind)
		}
		a.jobMu.Lock()
		defer a.jobMu.Unlock()
		a.job.Running = false
		a.job.MigrationWarning = nil
		a.migrationAnswer = nil
		a.job.Request = ""
		a.job.MigratingID = ""
		a.job.MigratingIDs = nil
		a.job.clearFileProgress()
		a.job.Phase = ""
		a.job.Cancelled = cancelled
		if err != nil {
			a.job.Error = err.Error()
		}
		a.flushLog()
		if saveErr := a.store.saveJob(a.job); saveErr != nil {
			a.job.HistoryError = "Activity history could not be saved: " + saveErr.Error()
		}
		if a.job.HistoryError != "" {
			logging.New(false, nil).Error("[catalog] %s", a.job.HistoryError)
		}
	}()
	return nil
}

type filteredLogPage struct {
	Text  string `json:"text"`
	Page  int    `json:"page"`
	Pages int    `json:"pages"`
}

func logLineMatches(line []byte, level string) bool {
	switch {
	case bytes.HasPrefix(line, []byte("WARNING: ")):
		return level == "warning" || level == "problems"
	case bytes.HasPrefix(line, []byte("ERROR: ")):
		return level == "error" || level == "problems"
	case bytes.HasPrefix(line, []byte("[DEBUG] ")):
		return level == "debug"
	default:
		return level == "info" && len(bytes.TrimSpace(line)) > 0
	}
}

func (a *App) filteredLog(ctx context.Context, id string, number int, level string, tail bool) (filteredLogPage, bool, error) {
	a.jobMu.Lock()
	job := a.job
	var live []byte
	if job.ID == id {
		live = bytes.Clone(a.logTail)
	}
	a.jobMu.Unlock()

	var result filteredLogPage
	err := a.store.db.View(func(tx *bolt.Tx) error {
		if job.ID != id {
			data := tx.Bucket([]byte("activity")).Get([]byte(id))
			if data == nil {
				return nil
			}
			if err := json.Unmarshal(data, &job); err != nil {
				return err
			}
		}
		bucket := tx.Bucket([]byte("activity-log"))
		var text bytes.Buffer
		pageBytes := 0
		// Fill pages from matching lines in order, across storage batches.
		// Retain one page at a time and keep oversized lines intact.
		for i := 1; i <= job.Pages; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			page := bucket.Get(logKey(id, i))
			if i == job.Pages && len(live) != 0 {
				page = live
			}
			for line := range bytes.Lines(page) {
				if !logLineMatches(line, level) {
					continue
				}
				if pageBytes == 0 || len(line) > activityLogPageBytes-pageBytes {
					result.Pages++
					pageBytes = 0
					if tail || result.Pages <= number {
						text.Reset()
						result.Page = result.Pages
					}
				}
				pageBytes += len(line)
				if result.Page == result.Pages {
					text.Write(line)
				}
			}
		}
		result.Text = text.String()
		return nil
	})
	return result, job.ID == id, err
}

func (a *App) activityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/activity", func(w http.ResponseWriter, _ *http.Request) {
		jobs, err := a.store.history(false)
		if err != nil {
			http.Error(w, "Cannot read activity history", http.StatusInternalServerError)
			return
		}
		writeJSON(w, jobs)
	})
	mux.HandleFunc("GET /api/activity/{id}/{page}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		page, err := strconv.Atoi(r.PathValue("page"))
		if err != nil || page < 1 {
			http.Error(w, "Invalid log page", http.StatusBadRequest)
			return
		}
		query := r.URL.Query()
		if level := query.Get("level"); level != "" {
			switch level {
			case "info", "warning", "error", "debug", "problems":
			default:
				http.Error(w, "Invalid log level", http.StatusBadRequest)
				return
			}
			filtered, found, err := a.filteredLog(r.Context(), id, page, level, query.Get("tail") == "true")
			if err != nil {
				http.Error(w, "Cannot read activity log", http.StatusInternalServerError)
				return
			}
			if !found {
				http.Error(w, "Log page unavailable", http.StatusNotFound)
				return
			}
			writeJSON(w, filtered)
			return
		}
		a.jobMu.Lock()
		live := a.job.ID == id && a.job.Pages == page && len(a.logTail) > 0
		var text string
		if live {
			text = string(a.logTail)
		}
		a.jobMu.Unlock()
		if !live {
			err = a.store.db.View(func(tx *bolt.Tx) error {
				text = string(tx.Bucket([]byte("activity-log")).Get(logKey(id, page)))
				return nil
			})
			if err != nil {
				http.Error(w, "Cannot read activity log", http.StatusInternalServerError)
				return
			}
		}
		if text == "" {
			http.Error(w, "Log page unavailable", http.StatusNotFound)
			return
		}
		writeJSON(w, text)
	})
	mux.HandleFunc("POST /api/activity/{id}/dismiss", func(w http.ResponseWriter, r *http.Request) {
		a.jobMu.Lock()
		defer a.jobMu.Unlock()
		if a.job.ID != r.PathValue("id") || a.job.Running {
			http.Error(w, "Activity changed. Refresh and try again.", http.StatusConflict)
			return
		}
		job := a.job
		job.Dismissed = true
		if err := a.store.saveJob(job); err != nil {
			http.Error(w, "Cannot save dismissal", http.StatusInternalServerError)
			return
		}
		a.job = job
		writeJSON(w, job)
	})
}
