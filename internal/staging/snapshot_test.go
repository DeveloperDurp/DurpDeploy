package staging

import (
	"archive/tar"
	"bytes"
	"context"
	"durpdeploy/internal/config"
	"durpdeploy/internal/testutil"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
)

func snapshotFixture(t *testing.T, files map[string]string) Snapshot {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "stage")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	writer := tar.NewWriter(file)
	for name, data := range files {
		if err := writer.WriteHeader(
			&tar.Header{
				Name:     name,
				Mode:     0644,
				Size:     int64(len(data)),
				Typeflag: tar.TypeReg,
			},
		); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	snapshot, err := Read(t.Context(), file)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestSnapshotMergeCombinesChangesAndDeletions(t *testing.T) {
	base := snapshotFixture(
		t,
		map[string]string{
			"shared":     "base",
			"remove":     "old",
			"dir/stable": "keep",
		},
	)
	left := snapshotFixture(
		t,
		map[string]string{
			"shared":     "new",
			"dir/stable": "keep",
			"dir/left":   "left",
		},
	)
	right := snapshotFixture(
		t,
		map[string]string{
			"shared":     "new",
			"remove":     "old",
			"dir/stable": "keep",
			"right":      "right",
		},
	)
	merged, err := mergeFixture(t, base, []Snapshot{left, right})
	if err != nil {
		t.Fatal(err)
	}
	var buffer bytes.Buffer
	if err := merged.Write(t.Context(), &buffer); err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(&buffer)
	actual := make(map[string]string)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Typeflag == tar.TypeDir {
			continue
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		actual[header.Name] = string(data)
	}
	if len(actual) != 4 || actual["shared"] != "new" ||
		actual["dir/stable"] != "keep" ||
		actual["dir/left"] != "left" ||
		actual["right"] != "right" {
		t.Fatalf("merged files = %v", actual)
	}
}

func TestSnapshotMergeRejectsConflicts(t *testing.T) {
	for _, scenario := range []struct {
		name              string
		base, left, right map[string]string
	}{
		{"different writes", nil, map[string]string{"file": "left"}, map[string]string{"file": "right"}},
		{"delete versus change", map[string]string{"file": "base"}, nil, map[string]string{"file": "right"}},
		{"ancestor deletion", map[string]string{"dir/file": "base"}, nil, map[string]string{"dir/file": "base", "dir/new": "right"}},
		{"file versus directory", nil, map[string]string{"dir": "file"}, map[string]string{"dir/file": "right"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			_, err := mergeFixture(
				t,
				snapshotFixture(t, scenario.base),
				[]Snapshot{
					snapshotFixture(t, scenario.left),
					snapshotFixture(t, scenario.right),
				},
			)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("conflict error = %v", err)
			}
		})
	}
}

func TestSnapshotRejectsUnsafeArchives(t *testing.T) {
	for _, scenario := range []struct {
		name     string
		headers  []*tar.Header
		trailing bool
	}{
		{"traversal", []*tar.Header{{Name: "../escape", Typeflag: tar.TypeReg}}, false},
		{"absolute", []*tar.Header{{Name: "/escape", Typeflag: tar.TypeReg}}, false},
		{"symlink", []*tar.Header{{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}}, false},
		{"duplicate", []*tar.Header{{Name: "file", Typeflag: tar.TypeReg}, {Name: "file", Typeflag: tar.TypeReg}}, false},
		{"ancestor file", []*tar.Header{{Name: "dir/file", Typeflag: tar.TypeReg}, {Name: "dir", Typeflag: tar.TypeReg}}, false},
		{"oversized", []*tar.Header{{Name: "file", Typeflag: tar.TypeReg, Size: MaxBytes + 1}}, false},
		{"trailing payload", nil, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "archive")
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Close(t, file)
			writer := tar.NewWriter(file)
			for _, header := range scenario.headers {
				if err := writer.WriteHeader(header); err != nil {
					t.Fatal(err)
				}
			}
			closeErr := writer.Close()
			if scenario.name != "oversized" && closeErr != nil {
				t.Fatal(closeErr)
			}
			if scenario.trailing {
				if _, err := file.WriteString("hidden"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Read(t.Context(), file); !errors.Is(err, ErrInvalid) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestSnapshotHonorsCancellation(t *testing.T) {
	fixture := snapshotFixture(t, map[string]string{"file": "data"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := fixture.Write(ctx, io.Discard); !errors.Is(
		err,
		context.Canceled,
	) {
		t.Fatalf("write error = %v", err)
	}
}

func TestSnapshotTrailerPropagatesCancellation(t *testing.T) {
	var buf bytes.Buffer
	writer := tar.NewWriter(&buf)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	count := &boundedReader{
		ctx:       ctx,
		reader:    bytes.NewReader(buf.Bytes()),
		remaining: int64(buf.Len()),
	}
	if err := checkSnapshotTrailer(count); !errors.Is(err, context.Canceled) {
		t.Fatalf("trailer cancel error = %v, want context.Canceled", err)
	}
}

func TestSnapshotHeaderAndTrailerPropagateIOError(t *testing.T) {
	closed, err := os.CreateTemp(t.TempDir(), "closed")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readSnapshotEntries(
		t.Context(), closed, config.Defaults().Limits.Staging,
	); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("header I/O error = %v, want os.ErrClosed", err)
	}
	ioErr := errors.New("disk read failed")
	count := &boundedReader{
		ctx:       t.Context(),
		reader:    errReader{err: ioErr},
		remaining: 16 << 20,
	}
	if err := checkSnapshotTrailer(count); !errors.Is(err, ioErr) {
		t.Fatalf("trailer I/O error = %v, want %v", err, ioErr)
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestSnapshotRejectsTruncatedContent(t *testing.T) {
	for _, size := range []int{0, 512} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "truncated")
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Close(t, file)
			writer := tar.NewWriter(file)
			for _, header := range []*tar.Header{
				{Name: "empty", Typeflag: tar.TypeReg},
				{Name: "truncated", Typeflag: tar.TypeReg, Size: 2048},
			} {
				if err := writer.WriteHeader(header); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := writer.Write(
				bytes.Repeat([]byte("x"), size),
			); err != nil {
				t.Fatal(err)
			}
			if _, err := Read(t.Context(), file); !errors.Is(err, ErrInvalid) {
				t.Fatalf("truncated content error = %v", err)
			}
		})
	}
}
