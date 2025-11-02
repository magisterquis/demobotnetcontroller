// Package server - Core server code
package server

/*
 * server.go
 * Core server code
 * By J. Stuart McMurray
 * Created 20251030
 * Last Modified 20251102
 */

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/magisterquis/curlrevshell/lib/ctxerrgroup"
)

// DefaultIOTimeout is more or less how long a request can last and how long an
// idle connection can stay idle, by default.
// It's also how long we wait for the server to terminate when the context
// comes done.
const DefaultIOTimeout = time.Minute

// IDAlphabet are the characters allowed in IDs.
const IDAlphabet = "abcdefghikjlmnopqrstuvwxyz" +
	"ABCDEFGHIJKLMNOPRQSTUVWXYZ" +
	"0123456789-."

// idParam is the URL parameter containing the ID.
const idParam = "id"

// TaskingSuffix is appended to an ID to form a tasking filename.
const TaskingSuffix = "_task"

// Serve serves bots on the given listener, using root as the root from which
// to retrieve tasking and to which to store output.
func Serve(
	ctx context.Context,
	sl *slog.Logger,
	l net.Listener,
	prefix string,
	root *os.Root,
	ioTimeout time.Duration,
) error {
	/* Set up routes. */
	prefix = CleanPrefix(prefix)
	h := handler{sl: sl, root: root, prefix: prefix}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("GET "+prefix+"{"+idParam+"...}", h.handleTasking)
	mux.HandleFunc("POST "+prefix+"{"+idParam+"...}", h.handleOutput)
	mux.HandleFunc("PUT "+prefix+"{"+idParam+"...}", h.handleOutput)

	/* Server, which requires the prefix. */
	svr := http.Server{
		Handler:      mux,
		ReadTimeout:  cmp.Or(ioTimeout, DefaultIOTimeout),
		WriteTimeout: cmp.Or(ioTimeout, DefaultIOTimeout),
		IdleTimeout:  cmp.Or(ioTimeout, DefaultIOTimeout),
		ErrorLog: slog.NewLogLogger(
			slog.Default().Handler(),
			slog.LevelDebug,
		),
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	/* Start the server plus something to watch for the context closing. */
	eg, ctx := ctxerrgroup.WithContext(ctx)
	eg.GoTag(ctx, "server", func(context.Context) error {
		if err := svr.Serve(l); nil != err &&
			!errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	})
	eg.GoTag(ctx, "waiter", func(ctx context.Context) error {
		<-ctx.Done()
		toCtx, cancel := context.WithTimeout(
			context.Background(),
			DefaultIOTimeout,
		)
		defer cancel()
		return svr.Shutdown(toCtx)
	})

	/* Wait for something to go wrong. */
	return eg.Wait()
}

// CleanPrefix ensures prefix starts with a / and ends with no /.
func CleanPrefix(prefix string) string {
	prefix = strings.TrimLeft(prefix, "/")
	prefix = strings.TrimRight(prefix, "/")
	if 0 == len(prefix) {
		return "/"
	}
	return "/" + prefix + "/"
}

// handler holds the HTTP handler functions.  It's really just a handy way to
// pass them sl and root.
type handler struct {
	sl     *slog.Logger
	root   *os.Root
	prefix string
}

// handleTasking responds to a request for tasking with the contents of the
// tasking file with the same name as the last path element of the request plus
// _task, if it exists.
func (h handler) handleTasking(w http.ResponseWriter, r *http.Request) {
	sw := stopwatchStart()
	id, sl := h.getIDAndLogger(r)
	if "" == id { /* Don't tell it's not ok. */
		w.WriteHeader(http.StatusNotFound)
		return
	}

	/* File with tasking, maybe. */
	fn := id + TaskingSuffix
	f, err := h.root.Open(fn)
	if errors.Is(err, os.ErrNotExist) {
		sl.Debug("No tasking")
		return
	} else if nil != err {
		sl.Error(
			"Could not open tasking file",
			"filename", fn,
			"error", err,
		)
		return
	}
	defer f.Close()
	if err := h.root.Remove(fn); nil != err {
		sl.Error(
			"Unable to remove tasking file",
			"filename", fn,
			"error", err,
		)
		return
	}

	/* Send it. */
	n, err := io.Copy(w, f)
	sl = sl.With(
		"size", n,
		"duration", sw(),
	)
	lf := sl.Info
	if nil != err {
		sl = sl.With("error", err)
		lf = sl.Error
	} else if 0 == n {
		lf = sl.Debug
	}
	lf("Tasking")
}

// handleOutput appends the contents of the request body to the file with the
// same name as the last path element of the request.
func (h handler) handleOutput(w http.ResponseWriter, r *http.Request) {
	sw := stopwatchStart()
	id, sl := h.getIDAndLogger(r)
	if "" == id { /* Don't tell it's not ok. */
		w.WriteHeader(http.StatusNotFound)
		return
	}

	/* Open the output file and make sure it's updated. */
	f, err := h.root.OpenFile(
		id,
		os.O_CREATE|os.O_WRONLY|os.O_APPEND,
		0660,
	)
	if nil != err {
		sl.Error(
			"Could not open output file",
			"filename", id,
			"error", err,
		)
		return
	}
	defer f.Close()

	/* Save the body. */
	n, err := io.Copy(f, r.Body)
	sl = sl.With(
		"size", n,
		"duration", sw(),
	)

	/* Log what we did. */
	lf := sl.Info
	if nil != err {
		sl = sl.With("error", err)
		lf = sl.Error
	} else if 0 == n {
		lf = sl.Debug
	}
	lf("Output")
}

// getIDAndLogger gets the last part of the path in r and makes sure it's only
// letters, digits, hyphens, and dots.
// The ID's output file is touched and a log generated if the file was created.
func (h handler) getIDAndLogger(r *http.Request) (string, *slog.Logger) {
	/* Logger with request info. */
	raddr := r.RemoteAddr
	host := r.Host
	if testing.Testing() {
		raddr = "test_remote_addr"
		host = "test_host"
	}
	sl := h.sl.With(
		slog.Group(
			"request",
			"remote_address", raddr,
			"method", r.Method,
			"host", host,
			"request_uri", r.RequestURI,
			"user_agent", r.UserAgent(),
		),
	)

	/* Get and check the ID. */
	id := r.PathValue(idParam)
	if rind := strings.LastIndex(id, "/"); -1 != rind {
		id = id[rind+1:]
	}
	if "" == id {
		sl.Warn("Empty ID")
		return "", nil
	}
	if "" != strings.Trim(id, IDAlphabet) {
		sl.Warn("Invalid ID")
		return "", nil
	}
	sl = sl.With("id", id)

	/* Touch the output file. */
	now := time.Now()
	if err := h.root.Chtimes(
		id,
		time.Time{},
		now,
	); errors.Is(err, os.ErrNotExist) {
		/* New implant. */
		if f, err := h.root.OpenFile(
			id,
			os.O_CREATE|os.O_EXCL|os.O_RDONLY,
			0660,
		); nil != err && !errors.Is(err, os.ErrExist) {
			sl.Error(
				"Could not create output file",
				"filename", id,
				"error", err,
			)
		} else if nil == err {
			f.Close()
			sl.Info("New ID")
		}
	} else if nil != err {
		sl.Error(
			"Could not update output file mtime",
			"filename", id,
			"time", now.Format(time.RFC3339),
			"error", err,
		)
	}

	return id, sl
}

// stopwatchStart returns a function which returns the duration time since it
// was created as a string, rounded to milliseconds.
func stopwatchStart() func() string {
	start := time.Now()
	return func() string {
		if testing.Testing() {
			return "test_duration"
		}
		return time.Since(start).Round(time.Millisecond).String()
	}
}
