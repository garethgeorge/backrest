package ioutil

import (
	"bytes"
	"math"
	"sync"
	"testing"
)

func TestSizeLimitedWriter(t *testing.T) {
	var buf, cBuf bytes.Buffer
	w, cw := &SizeLimitedWriter{SizeTrackingWriter: SizeTrackingWriter{Writer: &buf}, Limit: 5}, &SizeLimitedWriter{SizeTrackingWriter: SizeTrackingWriter{Writer: &cBuf}, Limit: 32}
	n1, e1 := w.Write([]byte("abc"))
	n2, e2 := w.Write([]byte("defgh"))
	n3, e3 := w.Write([]byte("x"))
	_, e4 := (&SizeLimitedWriter{SizeTrackingWriter: SizeTrackingWriter{Writer: &bytes.Buffer{}}, Limit: math.MaxUint64}).Write([]byte("ok"))
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { _, _ = cw.Write([]byte("xxxxxxx")) })
	}
	wg.Wait()
	if n1 != 3 || e1 != nil || n2 != 2 || e2 == nil || n3 != 0 || e3 == nil || e4 != nil || buf.String() != "abcde" || cw.Size() != 32 || cBuf.Len() != 32 {
		t.Fatalf("got (%d,%v) (%d,%v) (%d,%v) %v %q size=%d/%d", n1, e1, n2, e2, n3, e3, e4, buf.String(), cw.Size(), cBuf.Len())
	}
}
