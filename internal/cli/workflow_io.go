package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

type nativeWorkflow struct {
	args        arguments
	read        workflowInput
	fail        workflowFailure
	out, errOut io.Writer
}

type workflowInput func(string) (json.RawMessage, error)
type workflowFailure func(error, int) int

func readWorkflowInput(in io.Reader, maximum int64) workflowInput {
	return func(path string) (json.RawMessage, error) {
		if path == "" {
			return nil, errors.New("input path is required")
		}
		var b []byte
		var e error
		if path == stdioPath {
			b, e = io.ReadAll(io.LimitReader(in, maximum+1))
			if int64(len(b)) > maximum {
				return nil, errors.New("input exceeds the size limit")
			}
		} else {
			b, e = runstore.ReadBoundedFile(path, maximum)
		}
		if e != nil {
			return nil, e
		}
		return b, nil
	}
}

func reportWorkflowFailure(ctx context.Context, errOut io.Writer) workflowFailure {
	return func(e error, code int) int {
		if cancelled := contextExit(ctx, errOut); cancelled != 0 {
			return cancelled
		}
		_, _ = fmt.Fprintln(errOut, e)
		return code
	}
}

func (w nativeWorkflow) publish(ctx context.Context, value any) int {
	if canceled := contextExit(ctx, w.errOut); canceled != 0 {
		return canceled
	}
	return outputValue(value, w.args.output, w.out, w.errOut)
}

func outputValue(value any, path string, out, errOut io.Writer) int {
	var err error
	if path != stdioPath && path != "" {
		err = runstore.AtomicJSON(path, value)
	} else {
		encoder := json.NewEncoder(out)
		encoder.SetEscapeHTML(false)
		err = encoder.Encode(value)
	}
	if err != nil {
		_, _ = fmt.Fprintln(errOut, "output could not be written:", err)
		return 5
	}
	return 0
}

func contextExit(ctx context.Context, errOut io.Writer) int {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		_, _ = fmt.Fprintln(errOut, "review deadline exceeded")
		return 124
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		_, _ = fmt.Fprintln(errOut, "review canceled")
		return 130
	}
	return 0
}

func writeEvents(path string, data []byte) error {
	if path == stdioPath {
		return errors.New("events require a separate file")
	}
	if info, e := os.Lstat(path); e == nil && !info.Mode().IsRegular() {
		return errors.New("events output is not a regular file")
	}
	if e := os.MkdirAll(filepath.Dir(path), 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".marina-events-*")
	if e != nil {
		return e
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if _, e = f.Write(data); e == nil {
		e = f.Sync()
	}
	if closeErr := f.Close(); e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}
