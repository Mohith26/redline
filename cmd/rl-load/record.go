package main

import (
	"encoding/binary"
	"io"
	"os"
	"sync"
)

// Record is a single per-request outcome, written to a compact binary log.
//
// Binary layout (little-endian, fixed width):
//
//	[0..3]   uint32  seq           request ordinal from the arrival loop
//	[4..11]  int64   sched_ns      scheduled start, ns since probe start
//	[12..19] int64   start_ns      actual start, ns since probe start
//	[20..27] int64   end_ns        end, ns since probe start
//	[28..31] uint32  latency_us    end-start in microseconds
//	[32..35] uint32  sched_lag_us  start-sched in microseconds (0 if negative)
//	[36..37] uint16  status        HTTP status; 0 = error
//	[38]     uint8   attempts      total attempts (1 = no retries)
//	[39]     uint8   err_class     0=ok, 1=timeout, 2=connrefused, 3=5xx, 4=4xx, 5=other
//	[40..41] uint16  route_idx     mix index of the chosen route
//
// Fixed size per record: 42 bytes. The log is written append-only; a separate
// index is not needed because records are fixed-width.
const RecordSize = 42

// Err* classes.
const (
	ErrOK           uint8 = 0
	ErrTimeout      uint8 = 1
	ErrConnRefused  uint8 = 2
	Err5xx          uint8 = 3
	Err4xx          uint8 = 4
	ErrOther        uint8 = 5
)

// Record mirrors the binary layout above.
type Record struct {
	Seq        uint32
	SchedNS    int64
	StartNS    int64
	EndNS      int64
	LatencyUS  uint32
	SchedLagUS uint32
	Status     uint16
	Attempts   uint8
	ErrClass   uint8
	RouteIdx   uint16
}

// Encode marshals one Record into buf (which must be >= RecordSize bytes).
func (r *Record) Encode(buf []byte) {
	binary.LittleEndian.PutUint32(buf[0:4], r.Seq)
	binary.LittleEndian.PutUint64(buf[4:12], uint64(r.SchedNS))
	binary.LittleEndian.PutUint64(buf[12:20], uint64(r.StartNS))
	binary.LittleEndian.PutUint64(buf[20:28], uint64(r.EndNS))
	binary.LittleEndian.PutUint32(buf[28:32], r.LatencyUS)
	binary.LittleEndian.PutUint32(buf[32:36], r.SchedLagUS)
	binary.LittleEndian.PutUint16(buf[36:38], r.Status)
	buf[38] = r.Attempts
	buf[39] = r.ErrClass
	binary.LittleEndian.PutUint16(buf[40:42], r.RouteIdx)
}

// Decode unmarshals one Record from buf.
func (r *Record) Decode(buf []byte) {
	r.Seq = binary.LittleEndian.Uint32(buf[0:4])
	r.SchedNS = int64(binary.LittleEndian.Uint64(buf[4:12]))
	r.StartNS = int64(binary.LittleEndian.Uint64(buf[12:20]))
	r.EndNS = int64(binary.LittleEndian.Uint64(buf[20:28]))
	r.LatencyUS = binary.LittleEndian.Uint32(buf[28:32])
	r.SchedLagUS = binary.LittleEndian.Uint32(buf[32:36])
	r.Status = binary.LittleEndian.Uint16(buf[36:38])
	r.Attempts = buf[38]
	r.ErrClass = buf[39]
	r.RouteIdx = binary.LittleEndian.Uint16(buf[40:42])
}

// RecordLog is a buffered writer for Records.
type RecordLog struct {
	mu   sync.Mutex
	f    *os.File
	buf  []byte // scratch for one record
}

// OpenRecordLog opens path for writing; existing contents are truncated.
// If path is empty, the log is disabled and Write is a no-op.
func OpenRecordLog(path string) (*RecordLog, error) {
	if path == "" {
		return &RecordLog{}, nil
	}
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &RecordLog{f: f, buf: make([]byte, RecordSize)}, nil
}

// Write appends one record. Safe for concurrent use.
func (l *RecordLog) Write(r *Record) {
	if l == nil || l.f == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	r.Encode(l.buf)
	_, _ = l.f.Write(l.buf)
}

// Close flushes and closes the file.
func (l *RecordLog) Close() error {
	if l == nil || l.f == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.f.Close()
	l.f = nil
	return err
}

// ReadAll reads all records from r.
func ReadAll(rd io.Reader) ([]Record, error) {
	var out []Record
	buf := make([]byte, RecordSize)
	for {
		_, err := io.ReadFull(rd, buf)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		var rec Record
		rec.Decode(buf)
		out = append(out, rec)
	}
}
