// Package imageprobe reads a cloud image's virtual disk size from its URL without downloading it.
package imageprobe

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ErrUnknownFormat is returned when the image is not qcow2, so its virtual size cannot be read from a header.
// Raw and compressed images fall here.
var ErrUnknownFormat = errors.New("image is not qcow2")

// ErrUnreachable is returned when the image URL cannot be fetched: a network error or an HTTP error status.
var ErrUnreachable = errors.New("image url cannot be fetched")

// qcow2 header: magic "QFI\xfb" at offset 0, big-endian virtual size in bytes at offset 24.
const qcow2HeaderLen = 32

var qcow2Magic = []byte{'Q', 'F', 'I', 0xfb}

type Prober struct {
	client *http.Client
}

func New() *Prober {
	return &Prober{client: &http.Client{Timeout: 15 * time.Second}}
}

// VirtualSize fetches the first bytes of the image with a range request and returns the qcow2 virtual size.
func (p *Prober) VirtualSize(ctx context.Context, url string) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", qcow2HeaderLen-1))
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return 0, fmt.Errorf("%w: %s", ErrUnreachable, resp.Status)
	}
	// A server that ignores Range sends the whole file; only the header is read before closing.
	header := make([]byte, qcow2HeaderLen)
	if _, err := io.ReadFull(resp.Body, header); err != nil {
		return 0, ErrUnknownFormat
	}
	if size, ok := qcow2Size(header); ok {
		if binary.BigEndian.Uint64(header[8:16]) != 0 {
			return 0, ErrUnknownFormat // a backing file, which the importer would open
		}
		return size, nil
	}
	// Not qcow2: a raw disk or an ISO image is as large as its file. A compressed file or another disk format
	// is only sized once CDI has converted it.
	if _, err := ReadHeader(header, 0); err != nil {
		return 0, ErrUnknownFormat
	}
	if total := fileLength(resp); total > 0 {
		return total, nil
	}
	return 0, ErrUnknownFormat
}

// fileLength is the whole file's length from an answer to a range request: the total in Content-Range, or the
// length of a server that sent the whole file. It is 0 when the server does not say.
func fileLength(resp *http.Response) int64 {
	if resp.StatusCode == http.StatusPartialContent {
		_, total, found := strings.Cut(resp.Header.Get("Content-Range"), "/")
		if !found {
			return 0
		}
		n, err := strconv.ParseInt(total, 10, 64)
		if err != nil {
			return 0
		}
		return n
	}
	return max(resp.ContentLength, 0)
}
