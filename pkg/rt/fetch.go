package rt

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja_nodejs/eventloop"
)

// insecureClient is a shared http.Client that skips TLS certificate
// verification. Used by fetch when the caller passes
// { tls: { rejectUnauthorized: false } }. Created lazily so the default
// (verifying) path never allocates an extra transport.
var (
	insecureClientOnce sync.Once
	insecureClient     *http.Client
)

func getInsecureClient() *http.Client {
	insecureClientOnce.Do(func() {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		insecureClient = &http.Client{Transport: tr}
	})
	return insecureClient
}

// setupFetch registers global fetch(url, opts?), Headers, and Request classes,
// backed by Go's net/http. Requests whose URL starts with serverURL go through
// serverClient (when set) so the host can attach the plugin's identity.
func setupFetch(loop *eventloop.EventLoop, vm *goja.Runtime, serverURL string, serverClient *http.Client, tr *tracer) {
	setupHeaders(vm)
	setupURL(vm)
	setupRequest(vm)
	setupResponse(vm)

	vm.Set("fetch", func(call goja.FunctionCall) goja.Value {
		// Support both fetch(url, opts) and fetch(Request).
		arg0 := call.Argument(0)
		urlStr := ""
		if obj := arg0.ToObject(vm); obj != nil && obj.Get("_isRequest") != nil && obj.Get("_isRequest").ToBoolean() {
			urlStr = obj.Get("url").String()
			// Merge Request fields into a synthetic opts argument.
			if len(call.Arguments) < 2 || goja.IsUndefined(call.Argument(1)) {
				call.Arguments = append(call.Arguments[:0], arg0, arg0)
			}
		} else {
			urlStr = arg0.String()
		}

		method := "GET"
		var reqBody []byte
		goHeaders := http.Header{}
		reqCtx := context.Background()
		insecureTLS := false

		if len(call.Arguments) > 1 && !goja.IsUndefined(call.Argument(1)) {
			opts := call.Argument(1).ToObject(vm)
			if v := opts.Get("method"); v != nil && !goja.IsUndefined(v) {
				method = v.String()
			}
			if v := opts.Get("body"); v != nil && !goja.IsUndefined(v) && !goja.IsNull(v) {
				if obj := v.ToObject(vm); obj != nil {
					if flag := obj.Get("_isFormData"); flag != nil && flag.ToBoolean() {
						fd := obj.Get("_data").Export().(*formDataInternal)
						body, ct := fd.encode()
						reqBody = body
						goHeaders.Set("Content-Type", ct)
					} else if flag := obj.Get("_isURLSearchParams"); flag != nil && flag.ToBoolean() {
						usp := obj.Get("_data").Export().(*urlSearchParamsData)
						reqBody = []byte(usp.encode())
						if goHeaders.Get("Content-Type") == "" {
							goHeaders.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
						}
					} else {
						reqBody = exportBytes(vm, v)
					}
				} else {
					reqBody = exportBytes(vm, v)
				}
			}
			if v := opts.Get("headers"); v != nil && !goja.IsUndefined(v) {
				obj := v.ToObject(vm)
				// Support both plain objects and Headers instances.
				if forEach, ok := goja.AssertFunction(obj.Get("forEach")); ok {
					_, _ = forEach(v, vm.ToValue(func(val, key goja.Value) {
						goHeaders.Set(key.String(), val.String())
					}))
				} else {
					for _, k := range obj.Keys() {
						goHeaders.Set(k, obj.Get(k).String())
					}
				}
			}
			// Bun-style opt-out of TLS verification:
			//   fetch(url, { tls: { rejectUnauthorized: false } })
			if v := opts.Get("tls"); v != nil && !goja.IsUndefined(v) && !goja.IsNull(v) {
				if tlsObj := v.ToObject(vm); tlsObj != nil {
					if ru := tlsObj.Get("rejectUnauthorized"); ru != nil && !goja.IsUndefined(ru) && !ru.ToBoolean() {
						insecureTLS = true
					}
				}
			}
			if v := opts.Get("signal"); v != nil && !goja.IsUndefined(v) {
				sigObj := v.ToObject(vm)
				if ctxVal := sigObj.Get("_ctx"); ctxVal != nil {
					if ctx, ok := ctxVal.Export().(context.Context); ok {
						reqCtx = ctx
					}
				}
			}
		}

		promise, resolve, reject := vm.NewPromise()

		var opID uint64
		if tr != nil {
			tr.fetchCalls.Add(1)
			tr.lastFetch.Store(time.Now().UnixNano())
			opID = tr.begin(opFetch, method+" "+urlStr, jsStack(vm), "http")
		}
		// settle runs on the loop, or records that the loop refused it.
		settle := func(phase string, fn func(*goja.Runtime)) {
			tr.setPhase(opID, phase)
			if !loop.RunOnLoop(func(vm *goja.Runtime) {
				tr.end(opID)
				fn(vm)
			}) {
				tr.setPhase(opID, "loop terminated, never settled")
			}
		}

		go func() {
			var bodyReader io.Reader
			if len(reqBody) > 0 {
				bodyReader = strings.NewReader(string(reqBody))
			}
			req, err := http.NewRequestWithContext(reqCtx, method, urlStr, bodyReader)
			if err != nil {
				if tr != nil {
					tr.fetchFailed.Add(1)
				}
				settle("reject queued", func(vm *goja.Runtime) { _ = reject(vm.NewGoError(err)) })
				return
			}
			req.Header = goHeaders

			client := http.DefaultClient
			if insecureTLS {
				client = getInsecureClient()
			}
			if serverClient != nil && serverURL != "" && strings.HasPrefix(urlStr, serverURL) {
				client = serverClient
			}
			resp, err := client.Do(req)
			if err != nil {
				if tr != nil {
					tr.fetchFailed.Add(1)
				}
				settle("reject queued", func(vm *goja.Runtime) { _ = reject(vm.NewGoError(err)) })
				return
			}
			if tr != nil {
				tr.fetchDone.Add(1)
				if f := tr.response(method+" "+urlStr, resp.StatusCode); f != nil {
					resp.Body = &excerptBody{ReadCloser: resp.Body, done: func(b []byte) { tr.setFailBody(f, b) }}
				}
			}

			// Resolve immediately with a streaming response.
			settle("resolve queued", func(vm *goja.Runtime) {
				_ = resolve(makeStreamingResponse(loop, vm, resp, tr, method+" "+urlStr))
			})
		}()

		return vm.ToValue(promise)
	})
}

// makeStreamingResponse creates a Response object that streams the body
// lazily. The body is NOT read eagerly — getReader().read() pulls chunks
// from the Go http.Response.Body on demand via goroutines.
func makeStreamingResponse(loop *eventloop.EventLoop, vm *goja.Runtime, resp *http.Response, tr *tracer, what string) *goja.Object {
	obj := vm.NewObject()
	obj.Set("ok", resp.StatusCode >= 200 && resp.StatusCode < 300)
	obj.Set("status", resp.StatusCode)
	obj.Set("statusText", resp.Status)
	obj.Set("headers", makeHeadersFromGo(vm, resp.Header))

	ct := resp.Header.Get("Content-Type")
	streaming := strings.HasPrefix(ct, "application/connect+") || strings.HasPrefix(ct, "text/event-stream")

	// Shared body state: we may need the full body for text()/json(),
	// or stream it via getReader(). Only one path should be used.
	var (
		mu       sync.Mutex
		bodyDone bool
		bodyData []byte
		bodyErr  error
	)

	// readAll collects the full body (used by text/json). Safe to call
	// multiple times — only reads once.
	readAll := func() ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if bodyDone {
			return bodyData, bodyErr
		}
		bodyData, bodyErr = io.ReadAll(resp.Body)
		resp.Body.Close()
		bodyDone = true
		return bodyData, bodyErr
	}

	// body: ReadableStream-like with getReader()
	bodyObj := vm.NewObject()
	bodyObj.Set("getReader", func() *goja.Object {
		reader := vm.NewObject()

		reader.Set("read", func() goja.Value {
			p, res, rej := vm.NewPromise()
			opID := tr.begin(opRead, what, jsStack(vm), "io")
			tr.update(opID, func(op *traceOp) { op.stream = streaming })
			go func() {
				buf := make([]byte, 32*1024)
				n, err := resp.Body.Read(buf)
				// io.Reader may return 0, nil; read again rather than leave
				// the promise unsettled.
				for n == 0 && err == nil {
					if tr != nil {
						tr.emptyReads.Add(1)
					}
					n, err = resp.Body.Read(buf)
				}
				tr.setPhase(opID, "settle queued")
				if !loop.RunOnLoop(func(vm *goja.Runtime) {
					tr.end(opID)
					if n > 0 {
						result := vm.NewObject()
						result.Set("done", false)
						ab := vm.NewArrayBuffer(buf[:n])
						uint8, _ := vm.New(vm.Get("Uint8Array"), vm.ToValue(ab))
						result.Set("value", uint8)
						_ = res(result)
					} else if err != nil {
						if err == io.EOF {
							done := vm.NewObject()
							done.Set("done", true)
							done.Set("value", goja.Undefined())
							_ = res(done)
						} else {
							_ = rej(vm.NewGoError(err))
						}
					}
				}) {
					tr.setPhase(opID, "loop terminated, never settled")
				}
			}()
			return vm.ToValue(p)
		})

		reader.Set("releaseLock", func() {})
		reader.Set("cancel", func() {
			resp.Body.Close()
		})
		return reader
	})
	// pipeThrough connects this body to a TransformStream-like (e.g.
	// DecompressionStream). Returns the transform's readable side.
	bodyObj.Set("pipeThrough", func(call goja.FunctionCall) goja.Value {
		transform := call.Argument(0).ToObject(vm)
		pipeTo, _ := goja.AssertFunction(transform.Get("_pipeTo"))
		if pipeTo != nil {
			_, _ = pipeTo(nil, vm.ToValue(resp.Body))
		}
		return transform.Get("readable")
	})

	obj.Set("body", bodyObj)

	obj.Set("text", func() goja.Value {
		p, res, rej := vm.NewPromise()
		opID := tr.begin(opBody, what, jsStack(vm), "io")
		go func() {
			data, err := readAll()
			tr.setPhase(opID, "settle queued")
			loop.RunOnLoop(func(vm *goja.Runtime) {
				tr.end(opID)
				if err != nil {
					_ = rej(vm.NewGoError(err))
				} else {
					_ = res(string(data))
				}
			})
		}()
		return vm.ToValue(p)
	})

	obj.Set("json", func() goja.Value {
		p, res, rej := vm.NewPromise()
		opID := tr.begin(opBody, what, jsStack(vm), "io")
		go func() {
			data, err := readAll()
			tr.setPhase(opID, "settle queued")
			loop.RunOnLoop(func(vm *goja.Runtime) {
				tr.end(opID)
				if err != nil {
					_ = rej(vm.NewGoError(err))
					return
				}
				var v interface{}
				if err := json.Unmarshal(data, &v); err != nil {
					_ = rej(vm.NewGoError(err))
				} else {
					_ = res(vm.ToValue(v))
				}
			})
		}()
		return vm.ToValue(p)
	})

	return obj
}

// exportBytes extracts a byte slice from a JS value (ArrayBuffer, TypedArray, or string).
func exportBytes(vm *goja.Runtime, val goja.Value) []byte {
	if val == nil || goja.IsUndefined(val) || goja.IsNull(val) {
		return nil
	}
	if ab, ok := val.Export().(goja.ArrayBuffer); ok {
		return ab.Bytes()
	}
	obj := val.ToObject(vm)
	if bufVal := obj.Get("buffer"); bufVal != nil && !goja.IsUndefined(bufVal) {
		if ab, ok := bufVal.Export().(goja.ArrayBuffer); ok {
			raw := ab.Bytes()
			off, length := 0, len(raw)
			if o := obj.Get("byteOffset"); o != nil && !goja.IsUndefined(o) {
				off = int(o.ToInteger())
			}
			if l := obj.Get("byteLength"); l != nil && !goja.IsUndefined(l) {
				length = int(l.ToInteger())
			}
			if off+length <= len(raw) {
				return raw[off : off+length]
			}
			return raw
		}
	}
	return []byte(val.String())
}

// --- Response class ---

// setupResponse provides the Response constructor so plugins can do
// new Response(body, init?) like in the Fetch/Service Worker spec.
func setupResponse(vm *goja.Runtime) {
	vm.Set("Response", func(call goja.ConstructorCall) *goja.Object {
		body := ""
		if len(call.Arguments) > 0 && !goja.IsUndefined(call.Argument(0)) && !goja.IsNull(call.Argument(0)) {
			body = call.Argument(0).String()
		}

		status := 200
		statusText := "OK"
		if len(call.Arguments) > 1 && !goja.IsUndefined(call.Argument(1)) {
			opts := call.Argument(1).ToObject(vm)
			if v := opts.Get("status"); v != nil && !goja.IsUndefined(v) {
				status = int(v.ToInteger())
			}
			if v := opts.Get("statusText"); v != nil && !goja.IsUndefined(v) {
				statusText = v.String()
			}
		}

		call.This.Set("_body", body)
		call.This.Set("ok", status >= 200 && status < 300)
		call.This.Set("status", status)
		call.This.Set("statusText", statusText)
		call.This.Set("text", func() goja.Value {
			p, resolve, _ := vm.NewPromise()
			_ = resolve(vm.ToValue(body))
			return vm.ToValue(p)
		})
		call.This.Set("json", func() goja.Value {
			p, resolve, reject := vm.NewPromise()
			var v interface{}
			if err := json.Unmarshal([]byte(body), &v); err != nil {
				_ = reject(vm.NewGoError(err))
			} else {
				_ = resolve(vm.ToValue(v))
			}
			return vm.ToValue(p)
		})
		return nil
	})
}

// --- URL class ---

// setupURL provides a minimal URL constructor for libraries that parse URLs.
// new URL(url) → { href, protocol, hostname, port, pathname, search, hash, toString() }
func setupURL(vm *goja.Runtime) {
	vm.Set("URL", func(call goja.ConstructorCall) *goja.Object {
		rawURL := call.Argument(0).String()
		if len(call.Arguments) > 1 && !goja.IsUndefined(call.Argument(1)) {
			base := call.Argument(1).String()
			if parsed, err := url.Parse(base); err == nil {
				if ref, err := url.Parse(rawURL); err == nil {
					rawURL = parsed.ResolveReference(ref).String()
				}
			}
		}
		parsed, _ := url.Parse(rawURL)
		if parsed == nil {
			parsed = &url.URL{}
		}

		call.This.Set("href", parsed.String())
		call.This.Set("protocol", parsed.Scheme+":")
		call.This.Set("hostname", parsed.Hostname())
		call.This.Set("port", parsed.Port())
		call.This.Set("pathname", parsed.Path)
		call.This.Set("search", "")
		if parsed.RawQuery != "" {
			call.This.Set("search", "?"+parsed.RawQuery)
		}
		call.This.Set("hash", "")
		if parsed.Fragment != "" {
			call.This.Set("hash", "#"+parsed.Fragment)
		}
		call.This.Set("host", parsed.Host)
		call.This.Set("origin", parsed.Scheme+"://"+parsed.Host)

		// Build a URLSearchParams from the query string.
		uspCtor := vm.Get("URLSearchParams")
		if uspCtor != nil {
			qs := parsed.RawQuery
			usp, _ := vm.New(uspCtor, vm.ToValue(qs))
			call.This.Set("searchParams", usp)
		} else {
			call.This.Set("searchParams", vm.NewObject())
		}

		call.This.Set("toString", func() string { return parsed.String() })
		return nil
	})
}

// --- Request class ---

// setupRequest provides a minimal Request constructor for libraries like aws4fetch.
// new Request(url, init?) → { url, method, headers, body, _isRequest: true }
func setupRequest(vm *goja.Runtime) {
	vm.Set("Request", func(call goja.ConstructorCall) *goja.Object {
		url := call.Argument(0).String()
		call.This.Set("_isRequest", true)
		call.This.Set("url", url)
		call.This.Set("method", "GET")
		call.This.Set("body", goja.Null())
		call.This.Set("duplex", "half")

		// Create empty Headers by default.
		headersCtor := vm.Get("Headers")
		if headersCtor != nil {
			hdrs, _ := vm.New(headersCtor)
			call.This.Set("headers", hdrs)
		}

		if len(call.Arguments) > 1 && !goja.IsUndefined(call.Argument(1)) {
			opts := call.Argument(1).ToObject(vm)
			if v := opts.Get("method"); v != nil && !goja.IsUndefined(v) {
				call.This.Set("method", v.String())
			}
			if v := opts.Get("body"); v != nil && !goja.IsUndefined(v) {
				call.This.Set("body", v)
			}
			if v := opts.Get("headers"); v != nil && !goja.IsUndefined(v) {
				call.This.Set("headers", v)
			}
			if v := opts.Get("duplex"); v != nil && !goja.IsUndefined(v) {
				call.This.Set("duplex", v.String())
			}
		}
		return nil
	})
}

// --- Headers class ---

func setupHeaders(vm *goja.Runtime) {
	vm.Set("Headers", func(call goja.ConstructorCall) *goja.Object {
		store := make(map[string]string)
		obj := call.This

		obj.Set("get", func(name string) interface{} {
			v, ok := store[strings.ToLower(name)]
			if !ok {
				return nil
			}
			return v
		})
		obj.Set("set", func(name, value string) {
			store[strings.ToLower(name)] = value
		})
		obj.Set("has", func(name string) bool {
			_, ok := store[strings.ToLower(name)]
			return ok
		})
		obj.Set("delete", func(name string) {
			delete(store, strings.ToLower(name))
		})
		obj.Set("forEach", func(call goja.FunctionCall) goja.Value {
			cb, ok := goja.AssertFunction(call.Argument(0))
			if ok {
				for k, v := range store {
					_, _ = cb(nil, vm.ToValue(v), vm.ToValue(k))
				}
			}
			return goja.Undefined()
		})
		obj.Set("keys", func() goja.Value {
			keys := make([]interface{}, 0, len(store))
			for k := range store {
				keys = append(keys, k)
			}
			return vm.ToValue(keys)
		})
		obj.Set("values", func() goja.Value {
			vals := make([]interface{}, 0, len(store))
			for _, v := range store {
				vals = append(vals, v)
			}
			return vm.ToValue(vals)
		})
		obj.Set("entries", func() goja.Value {
			pairs := make([]interface{}, 0, len(store))
			for k, v := range store {
				pairs = append(pairs, []interface{}{k, v})
			}
			return vm.ToValue(pairs)
		})

		// Init from argument (object or existing Headers).
		if len(call.Arguments) > 0 && !goja.IsUndefined(call.Argument(0)) {
			init := call.Argument(0).ToObject(vm)
			if forEach, ok := goja.AssertFunction(init.Get("forEach")); ok {
				_, _ = forEach(call.Argument(0), vm.ToValue(func(val, key goja.Value) {
					store[strings.ToLower(key.String())] = val.String()
				}))
			} else {
				for _, k := range init.Keys() {
					store[strings.ToLower(k)] = init.Get(k).String()
				}
			}
		}

		return nil
	})
}

func makeHeadersFromGo(vm *goja.Runtime, hdr http.Header) goja.Value {
	ctor := vm.Get("Headers")
	fn, _ := goja.AssertFunction(ctor)
	init := vm.NewObject()
	for k, v := range hdr {
		if len(v) > 0 {
			init.Set(strings.ToLower(k), v[0])
		}
	}
	result, _ := vm.New(ctor, init)
	_ = fn
	return result
}

// excerptBody hands the start of a failed response's body to done, for the trace.
type excerptBody struct {
	io.ReadCloser
	buf  []byte
	done func([]byte)
	sent bool
}

func (e *excerptBody) Read(p []byte) (int, error) {
	n, err := e.ReadCloser.Read(p)
	if room := 300 - len(e.buf); room > 0 && n > 0 {
		e.buf = append(e.buf, p[:min(n, room)]...)
	}
	if (err != nil || len(e.buf) >= 300) && !e.sent {
		e.sent = true
		e.done(e.buf)
	}
	return n, err
}
