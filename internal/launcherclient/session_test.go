package launcherclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	launcherv1 "github.com/vansh5632/aic/gen/go/launcher/v1"
	"google.golang.org/protobuf/proto"
)

func TestFR22StaleEpochRejected(t *testing.T) {
	peerRead, clientWrite := io.Pipe()
	clientRead, peerWrite := io.Pipe()
	defer clientWrite.Close()
	defer peerWrite.Close()
	go scriptedPeer(peerRead, peerWrite, func(frame *launcherv1.ClientFrame) []*launcherv1.LauncherFrame {
		if frame.GetHello() != nil {
			return []*launcherv1.LauncherFrame{helloReply(frame, 2)}
		}
		return []*launcherv1.LauncherFrame{errorFrame(frame, launcherv1.ErrorCode_ERROR_CODE_STALE_SESSION, "session epoch is stale")}
	})

	session := New(clientRead, clientWrite)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := session.Hello(ctx, 2); err != nil {
		t.Fatal(err)
	}
	_, err := session.Launch(ctx, "req-launch", &launcherv1.Launch{AttemptId: "a1"})
	status, ok := err.(*StatusError)
	if !ok || status.Code != launcherv1.ErrorCode_ERROR_CODE_STALE_SESSION {
		t.Fatalf("got %v", err)
	}
}

func TestFR25SameAttemptNotRelaunched(t *testing.T) {
	peerRead, clientWrite := io.Pipe()
	clientRead, peerWrite := io.Pipe()
	defer clientWrite.Close()
	defer peerWrite.Close()
	var spawns int
	go scriptedPeer(peerRead, peerWrite, func(frame *launcherv1.ClientFrame) []*launcherv1.LauncherFrame {
		if frame.GetHello() != nil {
			return []*launcherv1.LauncherFrame{helloReply(frame, frame.GetSessionEpoch())}
		}
		launch := frame.GetLaunch()
		if launch == nil {
			return []*launcherv1.LauncherFrame{errorFrame(frame, launcherv1.ErrorCode_ERROR_CODE_INVALID_REQUEST, "not a launch")}
		}
		duplicate := spawns > 0 && launch.GetAttemptId() == "a1"
		if !duplicate {
			spawns++
		}
		return []*launcherv1.LauncherFrame{{
			LauncherInstanceId: "inst",
			SessionEpoch:       frame.GetSessionEpoch(),
			RequestId:          frame.GetRequestId(),
			Body: &launcherv1.LauncherFrame_LaunchReply{LaunchReply: &launcherv1.LaunchReply{
				Duplicate: duplicate,
				Observation: &launcherv1.AttemptObservation{
					AttemptId: launch.GetAttemptId(),
					Phase:     launcherv1.AttemptPhase_ATTEMPT_PHASE_RUNNING,
				},
			}},
		}}
	})

	session := New(clientRead, clientWrite)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := session.Hello(ctx, 4); err != nil {
		t.Fatal(err)
	}
	launch := &launcherv1.Launch{AttemptId: "a1", Argv: []string{"/bin/sleep", "1"}, LogMaxBytes: 1024}
	first, err := session.Launch(ctx, "req-1", launch)
	if err != nil {
		t.Fatal(err)
	}
	if first.GetDuplicate() {
		t.Fatal("first launch was a duplicate")
	}
	second, err := session.Launch(ctx, "req-2", launch)
	if err != nil {
		t.Fatal(err)
	}
	if !second.GetDuplicate() {
		t.Fatal("second launch was treated as a new process")
	}
	if spawns != 1 {
		t.Fatalf("spawns = %d", spawns)
	}
}

func TestChangedInstanceIsVisible(t *testing.T) {
	peerRead, clientWrite := io.Pipe()
	clientRead, peerWrite := io.Pipe()
	defer clientWrite.Close()
	defer peerWrite.Close()
	go scriptedPeer(peerRead, peerWrite, func(frame *launcherv1.ClientFrame) []*launcherv1.LauncherFrame {
		reply := helloReply(frame, 1)
		reply.LauncherInstanceId = otherInstanceID
		return []*launcherv1.LauncherFrame{reply}
	})
	session := New(clientRead, clientWrite)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := session.Hello(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if session.InstanceID() != otherInstanceID {
		t.Fatalf("instance %q", session.InstanceID())
	}
}

func TestChangedInstanceDoesNotSendLaunch(t *testing.T) {
	peerRead, clientWrite := io.Pipe()
	clientRead, peerWrite := io.Pipe()
	defer clientWrite.Close()
	defer peerWrite.Close()
	var launches atomic.Int32
	go scriptedPeer(peerRead, peerWrite, func(frame *launcherv1.ClientFrame) []*launcherv1.LauncherFrame {
		if frame.GetLaunch() != nil {
			launches.Add(1)
			return nil
		}
		reply := helloReply(frame, 1)
		reply.LauncherInstanceId = otherInstanceID
		return []*launcherv1.LauncherFrame{reply}
	})
	session := New(clientRead, clientWrite)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := session.Hello(ctx, 1); err != nil {
		t.Fatal(err)
	}
	stored, err := ParseInstanceID(testInstanceID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = session.LaunchIfUnchanged(ctx, true, stored, "req-launch", &launcherv1.Launch{AttemptId: "a1"})
	if !errors.Is(err, ErrInstanceChanged) {
		t.Fatalf("got %v", err)
	}
	if launches.Load() != 0 {
		t.Fatalf("launch frames sent: %d", launches.Load())
	}
}

func TestConcurrentReadLogSameRequestID(t *testing.T) {
	peerRead, clientWrite := io.Pipe()
	clientRead, peerWrite := io.Pipe()
	defer clientWrite.Close()
	defer peerWrite.Close()
	go scriptedPeer(peerRead, peerWrite, func(frame *launcherv1.ClientFrame) []*launcherv1.LauncherFrame {
		read := frame.GetReadLog()
		if read == nil {
			return nil
		}
		return []*launcherv1.LauncherFrame{{
			RequestId: frame.GetRequestId(),
			Body: &launcherv1.LauncherFrame_ReadLogReply{ReadLogReply: &launcherv1.ReadLogReply{
				Data:       []byte(frame.GetRequestId()),
				NextOffset: read.GetOffset() + 1,
			}},
		}}
	})
	session := New(clientRead, clientWrite)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(offset uint64) {
			defer wg.Done()
			reply, err := session.ReadLog(ctx, "job-1", "attempt", offset, 10)
			if err != nil {
				errCh <- err
				return
			}
			if reply.GetNextOffset() != offset+1 {
				errCh <- fmt.Errorf("offset %d reply %d", offset, reply.GetNextOffset())
			}
		}(uint64(i))
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

func scriptedPeer(r io.Reader, w io.Writer, handle func(*launcherv1.ClientFrame) []*launcherv1.LauncherFrame) {
	dec := &Decoder{}
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			for _, item := range dec.Push(buf[:n]) {
				if item.Bad {
					continue
				}
				var frame launcherv1.ClientFrame
				if proto.Unmarshal(item.Payload, &frame) != nil {
					continue
				}
				for _, reply := range handle(&frame) {
					encoded, encErr := Encode(reply)
					if encErr != nil {
						return
					}
					if _, werr := w.Write(encoded); werr != nil {
						return
					}
				}
			}
		}
		if err != nil {
			return
		}
	}
}

const (
	testInstanceID  = "00112233445566778899aabbccddeeff"
	otherInstanceID = "ffeeddccbbaa99887766554433221100"
)

func helloReply(frame *launcherv1.ClientFrame, epoch uint64) *launcherv1.LauncherFrame {
	return &launcherv1.LauncherFrame{
		LauncherInstanceId: testInstanceID,
		SessionEpoch:       epoch,
		RequestId:          frame.GetRequestId(),
		Body: &launcherv1.LauncherFrame_HelloReply{HelloReply: &launcherv1.HelloReply{
			ProtocolVersion: ProtocolVersion,
			CurrentEpoch:    epoch,
		}},
	}
}

func errorFrame(frame *launcherv1.ClientFrame, code launcherv1.ErrorCode, message string) *launcherv1.LauncherFrame {
	return &launcherv1.LauncherFrame{
		LauncherInstanceId: "inst",
		RequestId:          frame.GetRequestId(),
		Body: &launcherv1.LauncherFrame_Error{Error: &launcherv1.Error{
			Code:    code,
			Message: message,
		}},
	}
}
