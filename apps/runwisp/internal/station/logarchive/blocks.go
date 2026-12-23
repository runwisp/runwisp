// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logarchive

import (
	"bufio"
	"compress/flate"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"math"
)

// An archive is one gzip member (browsers' DecompressionStream rejects more).
// After every blockMinRaw raw bytes, at a line end, its deflate stream restarts
// with a sync flush, so each block starts byte-aligned and inflates on its own.
//
// The block table is the gzip header's FEXTRA subfield "RB", which other
// readers skip: byte rbVersion, then per block uvarint(compressed length) and
// uvarint(raw length), counted from the first deflate byte. It is dropped when
// it outgrows FEXTRA's 64 KiB.
const (
	blockMinRaw = 4 << 20
	rbVersion   = 1
)

type archiveBlock struct {
	compressed, raw int64
}

func deflateBlocks(dst io.Writer, src io.Reader) ([]archiveBlock, uint32, int64, error) {
	buffered := bufio.NewWriter(dst)
	out := &countingWriter{w: buffered}
	in := bufio.NewReader(src)
	crc := crc32.NewIEEE()
	var blocks []archiveBlock
	var total int64
	for last := false; !last; {
		fw, err := flate.NewWriter(out, flate.DefaultCompression)
		if err != nil {
			return nil, 0, 0, err
		}
		start := out.n
		raw, eof, err := copyBlock(io.MultiWriter(fw, crc), in)
		if err != nil {
			return nil, 0, 0, err
		}
		last = eof
		if last {
			err = fw.Close() // the final deflate block
		} else {
			err = fw.Flush()
		}
		if err != nil {
			return nil, 0, 0, err
		}
		blocks = append(blocks, archiveBlock{compressed: out.n - start, raw: raw})
		total += raw
	}
	return blocks, crc.Sum32(), total, buffered.Flush()
}

// copyBlock copies blockMinRaw bytes and on to the end of that line. eof
// reports nothing follows.
func copyBlock(dst io.Writer, in *bufio.Reader) (n int64, eof bool, err error) {
	n, err = io.CopyN(dst, in, blockMinRaw)
	if errors.Is(err, io.EOF) {
		return n, true, nil
	}
	if err != nil {
		return n, false, err
	}
	for {
		line, readErr := in.ReadSlice('\n')
		written, err := dst.Write(line)
		n += int64(written)
		switch {
		case err != nil:
			return n, false, err
		case readErr == nil:
			_, peekErr := in.Peek(1)
			return n, errors.Is(peekErr, io.EOF), nil
		case errors.Is(readErr, io.EOF):
			return n, true, nil
		case !errors.Is(readErr, bufio.ErrBufferFull):
			return n, false, readErr
		}
	}
}

func gzipHeader(blocks []archiveBlock) []byte {
	header := []byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 255} // ID1 ID2 CM=deflate FLG MTIME XFL OS=unknown
	table := []byte{rbVersion}
	for _, b := range blocks {
		table = binary.AppendUvarint(table, uint64(b.compressed))
		table = binary.AppendUvarint(table, uint64(b.raw))
	}
	const subfieldHeader = 4 // SI1 SI2 LEN
	if subfieldHeader+len(table) > math.MaxUint16 {
		return header
	}
	header[3] = 1 << 2 // FLG.FEXTRA
	header = binary.LittleEndian.AppendUint16(header, uint16(subfieldHeader+len(table)))
	header = append(header, 'R', 'B')
	header = binary.LittleEndian.AppendUint16(header, uint16(len(table)))
	return append(header, table...)
}

func gzipTrailer(crc uint32, size int64) []byte {
	trailer := binary.LittleEndian.AppendUint32(nil, crc)
	return binary.LittleEndian.AppendUint32(trailer, uint32(size)) // ISIZE is the size mod 2^32
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
