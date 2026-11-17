package unidash

// gRPC without a dependency: unary calls over Go's own HTTP/2 (unencrypted, or TLS), each request and reply one
// message with gRPC's 5-byte prefix, gzip compression, and the status in grpc-status and grpc-message.

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// gRPC status codes the receivers answer with.
const (
	grpcInvalid       = 3
	grpcExhausted     = 8
	grpcUnimplemented = 12
	grpcUnauthed      = 16
)

type grpcError struct {
	code int
	msg  string
}

func (e *grpcError) Error() string { return e.msg }

// grpc answers one unary method: call gets the request message and gives the reply's (nil for an empty one); its
// error is the sender's fault (INVALID_ARGUMENT). Reading and decoding wait on sem, as HTTP pushes do.
func (c *rcvConfig) grpc(sem *rcvSlots, call func(msg []byte) ([]byte, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
			http.Error(w, "this is a gRPC method", http.StatusUnsupportedMediaType)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "application/grpc")
		h.Set("Grpc-Accept-Encoding", "gzip")
		fail := func(err error) { // a trailers-only reply
			ge, ok := err.(*grpcError)
			if !ok {
				ge = &grpcError{grpcInvalid, err.Error()}
			}
			h.Set("Grpc-Status", strconv.Itoa(ge.code))
			h.Set("Grpc-Message", url.PathEscape(ge.msg))
			w.WriteHeader(http.StatusOK)
		}
		if !c.authorized(r) {
			fail(&grpcError{grpcUnauthed, "send the push key as authorization: Bearer KEY"})
			return
		}
		release, err := sem.take(w, r)
		if err != nil {
			fail(&grpcError{grpcInvalid, err.Error()})
			return
		}
		defer release()
		msg, err := grpcRead(w, r)
		var reply []byte
		if err == nil {
			reply, err = call(msg)
		}
		if err != nil {
			fail(err)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(reply))))
		w.Write(reply)
		h.Set(http.TrailerPrefix+"Grpc-Status", "0")
	}
}

// grpcRead reads a unary call's one message, gunzipping it, up to rcvMaxBody bytes.
func grpcRead(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	body := http.MaxBytesReader(w, r.Body, rcvMaxBody+5)
	var pre [5]byte
	if _, err := io.ReadFull(body, pre[:]); err != nil {
		return nil, &grpcError{grpcInvalid, "no message"}
	}
	n := binary.BigEndian.Uint32(pre[1:])
	if n > rcvMaxBody {
		return nil, &grpcError{grpcExhausted, fmt.Sprintf("message over %d bytes", rcvMaxBody)}
	}
	msg, err := io.ReadAll(io.LimitReader(body, int64(n))) // grown as it comes, not the length the sender claims
	if err != nil || len(msg) != int(n) {
		return nil, &grpcError{grpcInvalid, "message cut short"}
	}
	switch enc := r.Header.Get("Grpc-Encoding"); {
	case pre[0] == 0:
	case enc != "gzip":
		return nil, &grpcError{grpcUnimplemented, fmt.Sprintf("compression %q isn't taken, only gzip", enc)}
	default:
		zr, err := gzip.NewReader(bytes.NewReader(msg))
		if err != nil {
			return nil, &grpcError{grpcInvalid, err.Error()}
		}
		if msg, err = io.ReadAll(io.LimitReader(zr, rcvMaxBody+1)); err != nil {
			return nil, &grpcError{grpcInvalid, err.Error()}
		}
		if len(msg) > rcvMaxBody {
			return nil, &grpcError{grpcExhausted, fmt.Sprintf("message over %d bytes", rcvMaxBody)}
		}
	}
	return msg, nil
}
