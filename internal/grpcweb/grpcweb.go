package grpcweb

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	maxResponseBytes = 16 * 1024 * 1024
	frameHeaderSize  = 5
)

// StatusError represents a non-zero gRPC status returned via HTTP headers or gRPC-Web trailers.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return fmt.Sprintf("grpc error (code=%d): %s", e.Code, e.Message)
	}
	return fmt.Sprintf("grpc error (code=%d)", e.Code)
}

// Frame wraps a serialized protobuf payload into a single uncompressed gRPC-Web data frame.
func Frame(payload []byte) []byte {
	out := make([]byte, frameHeaderSize+len(payload))
	out[0] = 0x00
	binary.BigEndian.PutUint32(out[1:frameHeaderSize], uint32(len(payload)))
	copy(out[frameHeaderSize:], payload)
	return out
}

// ParseFrames splits a gRPC-Web response body into uncompressed data messages and trailer headers.
func ParseFrames(body []byte) ([][]byte, http.Header, error) {
	trailers := make(http.Header)
	var messages [][]byte

	off := 0
	for off < len(body) {
		if len(body)-off < frameHeaderSize {
			return nil, nil, errors.New("grpcweb: truncated frame header")
		}
		flags := body[off]
		length := int(binary.BigEndian.Uint32(body[off+1 : off+frameHeaderSize]))
		off += frameHeaderSize
		if length < 0 || len(body)-off < length {
			return nil, nil, errors.New("grpcweb: truncated frame payload")
		}
		payload := body[off : off+length]
		off += length

		switch flags {
		case 0x00:
			msg := make([]byte, len(payload))
			copy(msg, payload)
			messages = append(messages, msg)
		case 0x80:
			parseTrailerBlock(payload, trailers)
		default:
			return nil, nil, fmt.Errorf("grpcweb: unsupported frame flags 0x%02x", flags)
		}
	}
	return messages, trailers, nil
}

func parseTrailerBlock(payload []byte, out http.Header) {
	lines := strings.Split(string(payload), "\r\n")
	for _, line := range lines {
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		out.Add(key, strings.TrimSpace(v))
	}
}

// CallServerStream executes a gRPC-Web request and returns all decoded response frames.
func CallServerStream(
	ctx context.Context,
	cli *http.Client,
	endpoint string,
	headers map[string]string,
	reqPayload []byte,
) ([][]byte, error) {
	if cli == nil {
		return nil, errors.New("grpcweb: nil http client")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(Frame(reqPayload)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/grpc-web+proto")
	req.Header.Set("Accept", "application/grpc-web+proto")
	req.Header.Set("X-Grpc-Web", "1")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	resp, err := cli.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxResponseBytes {
		return nil, errors.New("grpcweb: response exceeds 16 MiB limit")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("grpcweb: unexpected HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	messages, trailers, err := ParseFrames(body)
	if err != nil {
		return nil, err
	}

	if err := checkGRPCStatus(resp.Header, trailers); err != nil {
		return nil, err
	}
	return messages, nil
}

// CallUnary executes a unary gRPC-Web request and returns the first response frame.
func CallUnary(
	ctx context.Context,
	cli *http.Client,
	endpoint string,
	headers map[string]string,
	reqPayload []byte,
) ([]byte, error) {
	msgs, err := CallServerStream(ctx, cli, endpoint, headers, reqPayload)
	if err != nil {
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, nil
	}
	return msgs[0], nil
}

func checkGRPCStatus(respHeaders, trailers http.Header) error {
	rawCode := strings.TrimSpace(trailers.Get("Grpc-Status"))
	rawMsg := trailers.Get("Grpc-Message")
	if rawCode == "" {
		rawCode = strings.TrimSpace(respHeaders.Get("Grpc-Status"))
		if rawMsg == "" {
			rawMsg = respHeaders.Get("Grpc-Message")
		}
	}
	if rawCode == "" {
		return nil
	}
	code, err := strconv.Atoi(rawCode)
	if err != nil {
		return fmt.Errorf("grpcweb: invalid grpc-status %q", rawCode)
	}
	if code == 0 {
		return nil
	}
	msg := strings.TrimSpace(rawMsg)
	if decoded, err := url.PathUnescape(msg); err == nil {
		msg = decoded
	}
	return &StatusError{Code: code, Message: msg}
}
