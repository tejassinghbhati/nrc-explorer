package kube

import "io"

// countingBody adds every byte read from a response body to a Counter.
//
// Counting on read rather than from Content-Length keeps the number honest for
// chunked and compressed responses, where the header is either absent or
// describes the compressed size rather than the JSON the client decodes.
type countingBody struct {
	inner   io.ReadCloser
	counter *Counter
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.inner.Read(p)
	if n > 0 {
		b.counter.respBytes.Add(int64(n))
	}

	return n, err
}

func (b *countingBody) Close() error { return b.inner.Close() }
