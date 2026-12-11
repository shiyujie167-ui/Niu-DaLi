package claude

import (
	"io"
	"sync/atomic"
	"time"

	"github.com/bytedance/gopkg/util/gopool"
)

// streamEndGrace is how long an upstream may take to end a finished stream.
const streamEndGrace = 5 * time.Second

// streamBody is the body of a Claude event stream. To an upstream, a body
// closed before its end is a client that hung up: an account pool logs the
// request as failed, and over HTTP/1.1 the connection is lost. Closing a
// finished stream therefore only releases the reader, and the end of the
// upstream body is read in the background.
type streamBody struct {
	*io.PipeReader
	upstream io.ReadCloser
	finished atomic.Bool
}

func newStreamBody(upstream io.ReadCloser) *streamBody {
	reader, writer := io.Pipe()
	gopool.Go(func() {
		defer func() { _ = upstream.Close() }()
		_, err := io.Copy(writer, upstream)
		_ = writer.CloseWithError(err)
		_, _ = io.Copy(io.Discard, upstream)
	})
	return &streamBody{PipeReader: reader, upstream: upstream}
}

func (b *streamBody) Close() error {
	_ = b.PipeReader.Close()
	if !b.finished.Load() {
		return b.upstream.Close()
	}
	time.AfterFunc(streamEndGrace, func() { _ = b.upstream.Close() })
	return nil
}
