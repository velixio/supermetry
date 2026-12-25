package sentryapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"testing"

	"supermetry/internal/debugfile"
	"supermetry/internal/shownerror"
)

func TestFileErrorTexts(t *testing.T) {
	for name, tt := range map[string]struct {
		err  error
		want string
	}{
		"file":           {errCacheTooLarge, errCacheTooLarge.Error()},
		"temporary file": {fmt.Errorf("read: %w", &fs.PathError{Op: "read", Path: "/srv/tmp/dif-1.bin", Err: errors.New("input/output error")}), shownerror.Text},
		"storage":        {fmt.Errorf("%w: store cache: %w", errServer, errors.New("bucket is gone")), shownerror.Text},
	} {
		if got := shownFileError(context.Background(), 1, tt.err); got != tt.want {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
}

func TestBuilderPanicIsAServerError(t *testing.T) {
	h := &Handler{deps: Deps{TempDir: t.TempDir()}}
	build := func(context.Context, debugfile.Object, io.ReaderAt, int64, io.Writer) ([]string, error) {
		panic("index out of range")
	}
	if _, _, _, err := h.buildOne(context.Background(), 1, "sum", CacheBuilder{Version: 1, Build: build}, debugfile.Object{}, nil, 0); !errors.Is(err, errServer) {
		t.Fatalf("error = %v, want a server error", err)
	}
}
