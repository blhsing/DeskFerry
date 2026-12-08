package screenview

import (
	"bytes"
	"io"
	"testing"
	"time"
)

// TestUrgentRecordsOvertakeWaitingFrames queues many large records while the
// connection is stalled, then one urgent (audio) record, and checks the
// urgent one is written before the waiting ones.
func TestUrgentRecordsOvertakeWaitingFrames(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	reader, writer := io.Pipe()
	sender, err := newRecordConn(nil, writer, key, key)
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := newRecordConn(reader, nil, key, key)
	if err != nil {
		t.Fatal(err)
	}
	queue := newRecordQueue(sender)
	defer queue.stop()
	frame := bytes.Repeat([]byte{1}, 512<<10)
	for range 20 {
		queue.send(recRects, frame)
	}
	time.Sleep(50 * time.Millisecond) // the writer is now blocked on the first frame
	if !queue.sendUrgent(recAudio, []byte("sound")) {
		t.Fatal("urgent record refused")
	}
	for position := 0; position < 21; position++ {
		recordType, payload, err := receiver.ReadRecord()
		if err != nil {
			t.Fatal(err)
		}
		if recordType == recAudio {
			if string(payload) != "sound" {
				t.Fatalf("audio payload %q", payload)
			}
			if position > 1 {
				t.Fatalf("audio waited behind %d frames", position)
			}
			return
		}
	}
	t.Fatal("the audio record never arrived")
}
