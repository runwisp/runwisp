// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package logutil

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"github.com/runwisp/runwisp/apps/runwisp/internal/model"
)

// The sidecar is one hidden file per run with everything but the log body:
// rotation metadata, line index and times, frame history and agent chat. It is an
// append-only stream of typed records, in any order:
//
//	[type:1][length:uint32 LE][payload:length]
//
// A torn last record after a kill -9 is ignored on read. Of the metadata
// records the last one wins.
const (
	recMeta  byte = 'm' // payload: JSON LogMeta
	recIndex byte = 'i' // payload: 8-byte LE byte offset (one per LogIndexInterval lines)
	recFrame byte = 'f' // payload: JSON frameHistoryEntry
	recChat  byte = 'c' // payload: JSON model.ChatBlock
	recTime  byte = 't' // payload: 8-byte LE line number, 8-byte LE Unix ms
)

// TimeResolution is how far apart time records are at least, so a busy log
// doesn't write one per line. A line's stored time is at most this much early.
const TimeResolution = 100 * time.Millisecond

// A type byte plus the payload length.
const sidecarRecordHeaderSize = 5

// maxSidecarRecord bounds allocation when the file is corrupt; no real record
// comes close. A record claiming more ends the scan.
const maxSidecarRecord = 32 * 1024 * 1024

// Sidecar is a decoded sidecar file; fields without records are zero.
type Sidecar struct {
	Meta   LogMeta
	Index  []int64              // byte offsets, one per LogIndexInterval lines (current segment)
	Frames map[int64][][]string // anchor line number -> recorded whole-region frames
	Chat   []json.RawMessage    // chat blocks as written; see ReadChat
}

func EncodeSidecarRecord(typ byte, payload []byte) []byte {
	buf := make([]byte, sidecarRecordHeaderSize+len(payload))
	buf[0] = typ
	binary.LittleEndian.PutUint32(buf[1:5], uint32(len(payload)))
	copy(buf[5:], payload)
	return buf
}

func MetaRecord(m LogMeta) []byte {
	payload, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return EncodeSidecarRecord(recMeta, payload)
}

// IndexRecord holds the byte offset of a chunk boundary. The Nth one in the
// current segment is chunk N.
func IndexRecord(offset int64) []byte {
	var payload [8]byte
	binary.LittleEndian.PutUint64(payload[:], uint64(offset))
	return EncodeSidecarRecord(recIndex, payload[:])
}

// LineTime is when a line was written. It holds for the lines after it too, up
// to the next record.
type LineTime struct {
	Line   int64
	UnixMs int64
}

func (t LineTime) Record() []byte {
	var payload [16]byte
	binary.LittleEndian.PutUint64(payload[:8], uint64(t.Line))
	binary.LittleEndian.PutUint64(payload[8:], uint64(t.UnixMs))
	return EncodeSidecarRecord(recTime, payload[:])
}

// ReadLineTimes returns the records that date the lines from first through last.
func ReadLineTimes(logPath string, first, last int64) []LineTime {
	var times []LineTime
	scanSidecar(logPath, func(typ byte) bool { return typ == recTime }, func(_ byte, payload []byte) {
		if len(payload) != 16 {
			return
		}
		t := LineTime{
			Line:   int64(binary.LittleEndian.Uint64(payload[:8])),
			UnixMs: int64(binary.LittleEndian.Uint64(payload[8:])),
		}
		if t.Line > last {
			return
		}
		if t.Line <= first {
			times = times[:0] // only the newest one up to first matters
		}
		times = append(times, t)
	})
	return times
}

// setLineTimes dates lines, which are in order. One without a record, as in a log
// from before 1.16, keeps 0.
func setLineTimes(logPath string, lines []LogLineRecord) {
	if len(lines) == 0 {
		return
	}
	times := ReadLineTimes(logPath, lines[0].LineNum, lines[len(lines)-1].LineNum)
	var now int64
	for i := range lines {
		for len(times) > 0 && times[0].Line <= lines[i].LineNum {
			now, times = times[0].UnixMs, times[1:]
		}
		lines[i].UnixMs = now
	}
}

// appendSidecar adds a record to a sidecar no LogWriter has open. It cuts off a
// torn last record first, or the new one would be read as part of it.
func appendSidecar(logPath string, rec []byte) error {
	size := scanSidecar(logPath, func(byte) bool { return false }, nil)
	f, err := os.OpenFile(MetaPath(logPath), os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	err = f.Truncate(size)
	if err == nil {
		_, err = f.WriteAt(rec, size)
	}
	return errors.Join(err, f.Close())
}

// FrameRecord is one settled group's frame history, keyed to its first line.
func FrameRecord(anchor int64, frames [][]string) ([]byte, error) {
	payload, err := json.Marshal(frameHistoryEntry{N: anchor, Frames: frames})
	if err != nil {
		return nil, err
	}
	return EncodeSidecarRecord(recFrame, payload), nil
}

// ChatRecord encodes one chat block. A later record with the same block ID
// replaces it.
func ChatRecord(block model.ChatBlock) ([]byte, error) {
	payload, err := json.Marshal(block)
	if err != nil {
		return nil, err
	}
	return RawChatRecord(payload), nil
}

// RawChatRecord frames a chat block read from Sidecar.Chat, to write it again.
func RawChatRecord(payload json.RawMessage) []byte {
	return EncodeSidecarRecord(recChat, payload)
}

// ReadChat returns a run's agent chat, each block in its latest version, in the
// order the blocks first appeared.
func ReadChat(logPath string) []model.ChatBlock {
	var blocks []model.ChatBlock
	for _, payload := range ReadSidecar(logPath).Chat {
		var block model.ChatBlock
		if json.Unmarshal(payload, &block) == nil {
			blocks = model.PutChatBlock(blocks, block)
		}
	}
	return blocks
}

// ReadSidecar returns a zero Sidecar for a missing file. It leaves out the line
// times, which can be many; see ReadLineTimes.
func ReadSidecar(logPath string) Sidecar {
	sc := Sidecar{Frames: map[int64][][]string{}}
	scanSidecar(logPath, func(typ byte) bool { return typ != recTime }, sc.apply)
	return sc
}

// scanSidecar visits the records of the wanted types. It stops at the first short
// or oversized record, so a torn trailing write is tolerated, and returns the
// size of the file up to there.
func scanSidecar(logPath string, want func(typ byte) bool, visit func(typ byte, payload []byte)) (size int64) {
	f, err := os.Open(MetaPath(logPath))
	if err != nil {
		return 0
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, ScanBufferSize)
	var hdr [sidecarRecordHeaderSize]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			break // EOF or torn header
		}
		length := binary.LittleEndian.Uint32(hdr[1:5])
		if length > maxSidecarRecord {
			break // corrupt length; stop
		}
		if want(hdr[0]) {
			payload := make([]byte, length)
			if _, err := io.ReadFull(r, payload); err != nil {
				break // torn trailing payload
			}
			visit(hdr[0], payload)
		} else if _, err := r.Discard(int(length)); err != nil {
			break
		}
		size += sidecarRecordHeaderSize + int64(length)
	}
	return size
}

// apply skips a malformed payload, so one bad record never discards the rest.
func (sc *Sidecar) apply(typ byte, payload []byte) {
	switch typ {
	case recMeta:
		var m LogMeta
		if json.Unmarshal(payload, &m) == nil {
			sc.Meta = m // last record wins
		}
	case recIndex:
		if len(payload) == 8 {
			sc.Index = append(sc.Index, int64(binary.LittleEndian.Uint64(payload)))
		}
	case recFrame:
		var e frameHistoryEntry
		if json.Unmarshal(payload, &e) == nil {
			sc.Frames[e.N] = e.Frames // last record per anchor wins
		}
	case recChat:
		sc.Chat = append(sc.Chat, payload)
	}
}
