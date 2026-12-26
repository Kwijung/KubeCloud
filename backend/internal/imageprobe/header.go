package imageprobe

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// HeaderLen is how many leading bytes of a file ReadHeader looks at.
const HeaderLen = qcow2HeaderLen

// ErrUploadFormat is returned for an uploaded file whose disk size is not known before it is converted:
// compressed files and vmdk, vhd and vhdx disks. CDI needs an upload's size before the file arrives.
var ErrUploadFormat = errors.New("upload qcow2, raw or iso files only")

// Magic numbers at offset 0 of the files ReadHeader refuses.
var unsizedMagics = [][]byte{
	{0x1f, 0x8b},                     // gzip
	{0xfd, '7', 'z', 'X', 'Z', 0x00}, // xz
	{0x28, 0xb5, 0x2f, 0xfd},         // zstd
	[]byte("BZh"),                    // bzip2
	[]byte("KDMV"),                   // vmdk sparse extent
	[]byte("vhdxfile"),               // vhdx
	[]byte("conectix"),               // vhd (dynamic disks keep a copy of the footer at the start)
}

// ReadHeader returns the virtual disk size of an uploaded file from its first bytes: the size in a qcow2
// header, or the file's own size for raw disks and ISO images.
func ReadHeader(header []byte, fileBytes int64) (int64, error) {
	if size, ok := qcow2Size(header); ok {
		return size, nil
	}
	for _, magic := range unsizedMagics {
		if bytes.HasPrefix(header, magic) {
			return 0, ErrUploadFormat
		}
	}
	return fileBytes, nil
}

// qcow2Size reads the virtual size of a qcow2 header: magic "QFI\xfb" at offset 0, big-endian size at 24.
func qcow2Size(header []byte) (int64, bool) {
	if len(header) < qcow2HeaderLen || !bytes.Equal(header[:4], qcow2Magic) {
		return 0, false
	}
	size := binary.BigEndian.Uint64(header[24:32])
	if size == 0 || size > 1<<50 {
		return 0, false
	}
	return int64(size), true
}
