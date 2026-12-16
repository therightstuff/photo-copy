package catalog

import (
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
	ID           string    `json:"id"`
	Kind         string    `json:"kind"`
	Started      time.Time `json:"started"`
	Running      bool      `json:"running"`
	Done         int       `json:"done"`
	Total        int       `json:"total"`
	Error        string    `json:"error"`
	Cancelled    bool      `json:"cancelled,omitempty"`
	Warnings     int       `json:"warnings,omitempty"`
	Detail       string    `json:"detail,omitempty"`
	Dismissed    bool      `json:"dismissed,omitempty"`
	Pages        int       `json:"pages"`
	HistoryError string    `json:"historyError,omitempty"`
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

func (w activityWriter) Write(p []byte) (int, error) {
	a := w.app
	a.jobMu.Lock()
	defer a.jobMu.Unlock()
	if len(a.logTail) > 0 && len(a.logTail)+len(p) > 32<<10 {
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
	return logging.New(false, io.MultiWriter(activityWriter{a}, os.Stderr))
}

func (a *App) start(kind string, fn func(context.Context) error) error {
	if !a.gate.TryLock() {
		return fmt.Errorf("another operation is running")
	}
	now := time.Now().UTC()
	a.jobMu.Lock()
	a.job = Job{ID: fmt.Sprintf("%020d-%s", now.UnixNano(), revision()), Started: now, Kind: kind, Running: true}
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
			log.Info("[catalog] %s failed; see Activity for details", kind)
		case a.jobState().Warnings > 0:
			log.Info("[catalog] %s completed with warnings", kind)
		default:
			log.Info("[catalog] %s completed successfully", kind)
		}
		a.jobMu.Lock()
		defer a.jobMu.Unlock()
		a.job.Running = false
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
