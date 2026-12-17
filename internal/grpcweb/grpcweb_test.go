package grpcweb

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func buildTrailerFrame(raw string) []byte {
	out := make([]byte, frameHeaderSize+len(raw))
	out[0] = 0x80
	binary.BigEndian.PutUint32(out[1:frameHeaderSize], uint32(len(raw)))
	copy(out[frameHeaderSize:], raw)
	return out
}

func TestCallUnaryAndServerStreamSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/grpc-web+proto" || r.Header.Get("X-Grpc-Web") != "1" {
			t.Fatalf("unexpected headers: %+v", r.Header)
		}
		if r.Header.Get("X-Test") != "ok" {
			t.Fatalf("missing custom header: %q", r.Header.Get("X-Test"))
		}
		reqBody, _ := io.ReadAll(r.Body)
		msgs, _, err := ParseFrames(reqBody)
		if err != nil || len(msgs) != 1 || string(msgs[0]) != "ping" {
			t.Fatalf("unexpected request frames: msgs=%v err=%v", msgs, err)
		}
		w.Header().Set("Content-Type", "application/grpc-web+proto")
		_, _ = w.Write(Frame([]byte("msg1")))
		_, _ = w.Write(Frame([]byte("msg2")))
		_, _ = w.Write(buildTrailerFrame("grpc-status: 0\r\ngrpc-message: ok\r\n"))
	}))
	defer srv.Close()

	ctx := context.Background()
	msgs, err := CallServerStream(ctx, srv.Client(), srv.URL+"/svc/Stream", map[string]string{"X-Test": "ok"}, []byte("ping"))
	if err != nil {
		t.Fatalf("CallServerStream failed: %v", err)
	}
	if len(msgs) != 2 || string(msgs[0]) != "msg1" || string(msgs[1]) != "msg2" {
		t.Fatalf("unexpected stream msgs: %v", msgs)
	}

	one, err := CallUnary(ctx, srv.Client(), srv.URL+"/svc/Unary", map[string]string{"X-Test": "ok"}, []byte("ping"))
	if err != nil || string(one) != "msg1" {
		t.Fatalf("CallUnary got (%q, %v)", string(one), err)
	}
}

func TestTrailerAndHeaderErrors(t *testing.T) {
	t.Run("trailer status error with percent decoding", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/grpc-web+proto")
			_, _ = w.Write(buildTrailerFrame("grpc-status: 16\r\ngrpc-message: token%20expired\r\n"))
		}))
		defer srv.Close()

		_, err := CallUnary(context.Background(), srv.Client(), srv.URL, nil, nil)
		var se *StatusError
		if !errors.As(err, &se) || se.Code != 16 || se.Message != "token expired" {
			t.Fatalf("expected StatusError(16, token expired), got %v", err)
		}
	})

	t.Run("header-only status error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/grpc-web+proto")
			w.Header().Set("Grpc-Status", "3")
			w.Header().Set("Grpc-Message", "missing%20timestamp")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		_, err := CallUnary(context.Background(), srv.Client(), srv.URL, nil, nil)
		var se *StatusError
		if !errors.As(err, &se) || se.Code != 3 || se.Message != "missing timestamp" {
			t.Fatalf("expected StatusError(3, missing timestamp), got %v", err)
		}
	})

	t.Run("truncated frame rejected", func(t *testing.T) {
		if _, _, err := ParseFrames([]byte{0x00, 0x00, 0x00}); err == nil {
			t.Fatal("expected error for truncated header")
		}
		if _, _, err := ParseFrames([]byte{0x00, 0x00, 0x00, 0x00, 0x05, 0x01}); err == nil {
			t.Fatal("expected error for truncated payload")
		}
	})
}
