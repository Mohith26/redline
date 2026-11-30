package main

import (
	"bytes"
	"testing"
)

func TestRecordRoundTrip(t *testing.T) {
	in := Record{
		Seq:        42,
		SchedNS:    1_000_000,
		StartNS:    1_050_000,
		EndNS:      1_200_000,
		LatencyUS:  150,
		SchedLagUS: 50,
		Status:     200,
		Attempts:   2,
		ErrClass:   Err5xx,
		RouteIdx:   3,
	}
	buf := make([]byte, RecordSize)
	in.Encode(buf)
	var out Record
	out.Decode(buf)
	if in != out {
		t.Fatalf("roundtrip mismatch:\nin=%+v\nout=%+v", in, out)
	}
}

func TestReadAll(t *testing.T) {
	// Encode 3 records and read them back.
	buf := new(bytes.Buffer)
	for i := 0; i < 3; i++ {
		rec := Record{Seq: uint32(i), Status: 200, Attempts: 1}
		b := make([]byte, RecordSize)
		rec.Encode(b)
		buf.Write(b)
	}
	recs, err := ReadAll(buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 3 {
		t.Fatalf("got %d records", len(recs))
	}
	for i, r := range recs {
		if r.Seq != uint32(i) {
			t.Errorf("record %d seq=%d", i, r.Seq)
		}
	}
}
