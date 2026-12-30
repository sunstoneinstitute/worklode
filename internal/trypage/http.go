//go:build js && wasm && trypage

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime/debug"
	"syscall/js"
)

// promise runs fn on its own goroutine and settles a JS promise with its
// result. Go code called from JS must not block, so everything goes through it.
func promise(fn func() (any, error)) js.Value {
	var executor js.Func
	executor = js.FuncOf(func(_ js.Value, args []js.Value) any {
		resolve, reject := args[0], args[1]
		go func() {
			defer executor.Release()
			v, err := fn()
			if err != nil {
				reject.Invoke(js.Global().Get("Error").New(err.Error()))
				return
			}
			resolve.Invoke(v)
		}()
		return nil
	})
	return js.Global().Get("Promise").New(executor)
}

// serveFunc wraps h as the JS function
//
//	serve({method, url, headers: [[name, value]...], body: Uint8Array|null}, sink) => cancel
//
// sink receives head(status, headers), then chunk(Uint8Array) for each flush,
// then end(). cancel ends the request's context, as a closed connection does.
func serveFunc(h http.Handler) js.Func {
	return js.FuncOf(func(_ js.Value, args []js.Value) any {
		in, sink := args[0], args[1]
		body := []byte{}
		if b := in.Get("body"); b.Truthy() {
			body = make([]byte, b.Get("byteLength").Int())
			js.CopyBytesToGo(body, b)
		}
		r := httptest.NewRequest(in.Get("method").String(), in.Get("url").String(), bytes.NewReader(body))
		hs := in.Get("headers")
		for i := range hs.Length() {
			r.Header.Add(hs.Index(i).Index(0).String(), hs.Index(i).Index(1).String())
		}
		ctx, cancel := context.WithCancel(context.Background())
		w := &sinkWriter{sink: sink, header: http.Header{}}
		go func() {
			defer cancel()
			defer w.finish()
			defer func() {
				if p := recover(); p != nil && p != http.ErrAbortHandler {
					fmt.Printf("panic serving %s %s: %v\n%s", r.Method, r.URL, p, debug.Stack())
					http.Error(w, "internal error", http.StatusInternalServerError)
				}
			}()
			h.ServeHTTP(w, r.WithContext(ctx))
		}()
		var release js.Func
		release = js.FuncOf(func(js.Value, []js.Value) any {
			cancel()
			release.Release()
			return nil
		})
		return release
	})
}

// sinkWriter is the http.ResponseWriter over a JS sink. It holds small
// writes back until a flush, as net/http's own writer does.
type sinkWriter struct {
	sink   js.Value
	header http.Header
	status int
	buf    []byte
	sent   bool
}

func (w *sinkWriter) Header() http.Header { return w.header }

func (w *sinkWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *sinkWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	w.buf = append(w.buf, p...)
	if len(w.buf) >= 256<<10 {
		w.Flush()
	}
	return len(p), nil
}

// Flush sends the head once, then whatever is buffered.
func (w *sinkWriter) Flush() {
	w.WriteHeader(http.StatusOK)
	if !w.sent {
		w.sent = true
		if len(w.buf) > 0 && w.header.Get("Content-Type") == "" {
			w.header.Set("Content-Type", http.DetectContentType(w.buf))
		}
		hs := js.Global().Get("Array").New()
		for name, vals := range w.header {
			for _, v := range vals {
				hs.Call("push", js.ValueOf([]any{name, v}))
			}
		}
		w.sink.Call("head", w.status, hs)
	}
	if len(w.buf) > 0 {
		w.sink.Call("chunk", toJS(w.buf))
		w.buf = w.buf[:0]
	}
}

func (w *sinkWriter) finish() {
	w.Flush()
	w.sink.Call("end")
}

func toJS(p []byte) js.Value {
	a := js.Global().Get("Uint8Array").New(len(p))
	js.CopyBytesToJS(a, p)
	return a
}
