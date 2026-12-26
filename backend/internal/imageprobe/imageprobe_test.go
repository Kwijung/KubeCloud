package imageprobe

import (
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func qcow2Header(virtualSize uint64) []byte {
	header := make([]byte, 512)
	copy(header, []byte{'Q', 'F', 'I', 0xfb})
	binary.BigEndian.PutUint32(header[4:8], 3)
	binary.BigEndian.PutUint64(header[24:32], virtualSize)
	return header
}

func TestVirtualSizeReadsQCOW2Header(t *testing.T) {
	var gotRange string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(qcow2Header(3758096384)[:32])
	}))
	defer server.Close()

	size, err := New().VirtualSize(context.Background(), server.URL+"/noble.img")
	if err != nil {
		t.Fatalf("virtual size: %v", err)
	}
	if size != 3758096384 {
		t.Fatalf("expected 3758096384, got %d", size)
	}
	if gotRange != "bytes=0-31" {
		t.Fatalf("expected a range request for the header, got %q", gotRange)
	}
}

func TestVirtualSizeWorksWhenServerIgnoresRange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(qcow2Header(2147483648))
	}))
	defer server.Close()

	size, err := New().VirtualSize(context.Background(), server.URL)
	if err != nil || size != 2147483648 {
		t.Fatalf("expected 2147483648, got %d (%v)", size, err)
	}
}

func TestVirtualSizeRejectsCompressedImages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(append([]byte{0x1f, 0x8b}, make([]byte, 62)...))
	}))
	defer server.Close()

	if _, err := New().VirtualSize(context.Background(), server.URL); !errors.Is(err, ErrUnknownFormat) {
		t.Fatalf("expected ErrUnknownFormat, got %v", err)
	}
}

// A raw disk or an ISO image is as large as its file: the total of a range answer, or the length of the whole.
func TestVirtualSizeOfARawFileIsItsLength(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-31/734003200")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(make([]byte, 32))
	}))
	defer server.Close()
	if size, err := New().VirtualSize(context.Background(), server.URL+"/alpine.iso"); err != nil || size != 734003200 {
		t.Fatalf("range answer: %d %v", size, err)
	}

	whole := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "4096")
		_, _ = w.Write(make([]byte, 4096))
	}))
	defer whole.Close()
	if size, err := New().VirtualSize(context.Background(), whole.URL); err != nil || size != 4096 {
		t.Fatalf("whole answer: %d %v", size, err)
	}

	unknown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-31/*")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(make([]byte, 32))
	}))
	defer unknown.Close()
	if _, err := New().VirtualSize(context.Background(), unknown.URL); !errors.Is(err, ErrUnknownFormat) {
		t.Fatalf("unknown length: %v", err)
	}
}

func TestVirtualSizeReportsHTTPErrors(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()

	if _, err := New().VirtualSize(context.Background(), server.URL); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("expected ErrUnreachable for a 404, got %v", err)
	}
	if _, err := New().VirtualSize(context.Background(), "http://127.0.0.1:1/none.img"); !errors.Is(err, ErrUnreachable) {
		t.Fatalf("expected ErrUnreachable for a refused connection, got %v", err)
	}
}

// CDI would open a qcow2's backing file inside its importer, so such an image is not taken from a URL either.
func TestVirtualSizeRefusesQCOW2WithBackingFile(t *testing.T) {
	header := qcow2Header(3758096384)
	binary.BigEndian.PutUint64(header[8:16], 0x200)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(header[:32])
	}))
	defer server.Close()
	if _, err := New().VirtualSize(context.Background(), server.URL+"/backed.qcow2"); !errors.Is(err, ErrUnknownFormat) {
		t.Fatalf("expected ErrUnknownFormat, got %v", err)
	}
}
