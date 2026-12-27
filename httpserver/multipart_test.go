package httpserver_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpserver/v3"
)

const uploadType = "multipart/form-data; boundary=b"

// uploadPart is one part of a body with the boundary b.
func uploadPart(field, file, content string) string {
	return "--b\r\nContent-Disposition: form-data; name=\"" + field + "\"; filename=\"" + file + "\"\r\n\r\n" + content + "\r\n"
}

// readUpload reads every part to its end, and says what arrived and why it stopped.
func readUpload(w http.ResponseWriter, r *http.Request, limits httpserver.MultipartLimits) (got []string, err error) {
	for part, err := range httpserver.MultipartParts(w, r, limits) {
		if err != nil {
			return got, err
		}
		content, err := io.ReadAll(part)
		if err != nil {
			return got, err
		}
		got = append(got, part.FormName()+"/"+part.FileName()+"="+string(content))
	}
	return got, nil
}

func uploadReason(err error) httpserver.MultipartReason {
	if refused, ok := errors.AsType[*httpserver.MultipartError](err); ok {
		return refused.Reason
	}
	return ""
}

func TestMultipartParts(t *testing.T) {
	t.Parallel()
	two := uploadPart("files", "a.png", "first") + uploadPart("files", "../b.png", "second") + "--b--\r\n"
	for name, c := range map[string]struct {
		contentType, body string
		limits            httpserver.MultipartLimits
		unknownLength     bool
		want              string
		reason            httpserver.MultipartReason
	}{
		"two files":                   {body: two, want: "files/a.png=first files/b.png=second"},
		"exactly at the limits":       {body: two, limits: httpserver.MultipartLimits{MaxBytes: int64(len(two)), MaxParts: 2, Fields: []string{"dir", "files"}}, want: "files/a.png=first files/b.png=second"},
		"no line end at the end":      {body: strings.TrimSuffix(two, "\r\n"), want: "files/a.png=first files/b.png=second"},
		"a form without parts":        {body: "--b--\r\n"},
		"json":                        {contentType: "application/json", body: "{}", reason: httpserver.MultipartNotMultipart},
		"mixed":                       {contentType: "multipart/mixed; boundary=b", body: two, reason: httpserver.MultipartNotMultipart},
		"a boundary that is too long": {contentType: "multipart/form-data; boundary=" + strings.Repeat("b", 71), body: two, reason: httpserver.MultipartNotMultipart},
		"cut inside a part":           {body: strings.TrimSuffix(uploadPart("files", "a.png", "first"), "\r\n"), reason: httpserver.MultipartMalformed},
		"cut inside the headers":      {body: uploadPart("files", "a.png", "first") + "--b\r\n", unknownLength: true, want: "files/a.png=first", reason: httpserver.MultipartMalformed},
		"cut inside a header line":    {body: uploadPart("files", "a.png", "first") + "--b\r\nContent-Disp", want: "files/a.png=first", reason: httpserver.MultipartMalformed},
		"no last boundary":            {body: uploadPart("files", "a.png", "first"), reason: httpserver.MultipartMalformed},
		"no boundary":                 {contentType: "multipart/form-data", body: two, reason: httpserver.MultipartNotMultipart},
		"too large by its length":     {body: two, limits: httpserver.MultipartLimits{MaxBytes: int64(len(two)) - 1}, reason: httpserver.MultipartTooLarge},
		"too large while it comes":    {body: uploadPart("files", "a.png", "first") + uploadPart("files", "b.png", strings.Repeat("x", 9000)) + "--b--\r\n", limits: httpserver.MultipartLimits{MaxBytes: 8000}, unknownLength: true, want: "files/a.png=first", reason: httpserver.MultipartTooLarge},
		"one part too many":           {body: two, limits: httpserver.MultipartLimits{MaxParts: 1}, want: "files/a.png=first", reason: httpserver.MultipartTooManyParts},
		"another field":               {body: two, limits: httpserver.MultipartLimits{Fields: []string{"file"}}, reason: httpserver.MultipartUnexpectedField},
		"a part without a name":       {body: "--b\r\nX: y\r\n\r\nz\r\n--b--\r\n", limits: httpserver.MultipartLimits{Fields: []string{"files"}}, reason: httpserver.MultipartUnexpectedField},
		"an empty body":               {reason: httpserver.MultipartMalformed},
		"text after the end":          {body: two + strings.Repeat("x", 100), limits: httpserver.MultipartLimits{MaxBytes: int64(len(two)) + 100}, want: "files/a.png=first files/b.png=second"},
		"too much after the end":      {body: two + strings.Repeat("x", 5000), limits: httpserver.MultipartLimits{MaxBytes: int64(len(two)) + 4900}, unknownLength: true, want: "files/a.png=first files/b.png=second", reason: httpserver.MultipartTooLarge},
		"a transfer encoding":         {body: "--b\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n=41 =my-secret\r\n--b--\r\n", want: "/==41 =my-secret"},
		"text after a part":           {body: "--b\r\n\r\n\r\n--b my-secret\r\n--b--\r\n", want: "/=", reason: httpserver.MultipartMalformed},
		"a header without its name":   {body: "--b\r\nmy-secret\r\n\r\n", reason: httpserver.MultipartMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(c.body))
			if c.contentType == "" {
				c.contentType = uploadType
			}
			r.Header.Set("Content-Type", c.contentType)
			if c.unknownLength {
				r.ContentLength = -1
			}
			got, err := readUpload(httptest.NewRecorder(), r, c.limits)
			if strings.Join(got, " ") != c.want || uploadReason(err) != c.reason || (err == nil) != (c.reason == "") {
				t.Errorf("read %q and %v; want %q and the reason %q", got, err, c.want, c.reason)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Errorf("the error repeats the upload: %v", err)
			}
		})
	}
}

func TestMultipartParts_onlyOnce(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(uploadPart("files", "a.png", "first")+"--b--\r\n"))
	r.Header.Set("Content-Type", uploadType)
	parts := httpserver.MultipartParts(httptest.NewRecorder(), r, httpserver.MultipartLimits{})
	for part := range parts {
		_, _ = io.Copy(io.Discard, part)
	}
	var second []error
	for _, err := range parts {
		second = append(second, err)
	}
	if len(second) != 1 || uploadReason(second[0]) != httpserver.MultipartMalformed {
		t.Errorf("a second reading = %v, want one refusal", second)
	}
}

// uploadOver sends the chunks as one body, waits before each of them, and returns the
// status of the answer. A chunk of no bytes is a wait that never ends.
func uploadOver(t *testing.T, http2 bool, handler http.HandlerFunc, gap time.Duration, chunks ...string) (int, error) {
	t.Helper()
	l := newPipeListener()
	protocols := new(http.Protocols)
	protocols.SetHTTP1(!http2)
	protocols.SetUnencryptedHTTP2(http2)
	srv := &http.Server{Handler: handler, Protocols: protocols}
	go func() { _ = srv.Serve(l) }()
	client := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return l.dial() }, Protocols: protocols}
	ctx, cancel := context.WithCancel(t.Context())
	defer func() {
		cancel()
		client.CloseIdleConnections()
		_ = srv.Close()
		time.Sleep(time.Second) // net/http lingers half a second on a connection it closes
	}()
	body, sender := io.Pipe()
	go func() {
		for _, chunk := range chunks {
			time.Sleep(gap)
			if chunk == "" {
				<-ctx.Done()
			}
			_, _ = io.WriteString(sender, chunk)
		}
		_ = sender.Close()
	}()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://app.example/", body)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", uploadType)
	for _, chunk := range chunks {
		r.ContentLength += int64(len(chunk))
	}
	if len(chunks) == 0 {
		r.Body = http.NoBody
	}
	if slices.Contains(chunks, "") {
		r.ContentLength += 1000
	}
	resp, err := client.RoundTrip(r)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode, nil
}

// The time counts only while the server waits for the client.
func TestMultipartParts_time(t *testing.T) {
	head, _, _ := strings.Cut(uploadPart("files", "a.png", "first"), "first")
	for name, http2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			t.Run("a slow client", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					status, err := uploadOver(t, http2, func(w http.ResponseWriter, r *http.Request) {
						got, err := readUpload(w, r, httpserver.MultipartLimits{})
						if err != nil || len(got) != 1 || got[0] != "files/a.png=1234" {
							t.Errorf("read %q and %v, want the whole file", got, err)
						}
					}, 50*time.Second, head, "1", "2", "3", "4", "\r\n--b--\r\n")
					if status != http.StatusOK || err != nil {
						t.Errorf("answer = %d, %v", status, err)
					}
				})
			})
			t.Run("a slow disk", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					status, err := uploadOver(t, http2, func(w http.ResponseWriter, r *http.Request) {
						for part, err := range httpserver.MultipartParts(w, r, httpserver.MultipartLimits{}) {
							if err != nil {
								t.Errorf("the next part = %v", err)
								return
							}
							time.Sleep(10 * time.Minute)
							if _, err := io.Copy(io.Discard, part); err != nil {
								t.Errorf("the rest of the part = %v", err)
							}
							time.Sleep(10 * time.Minute)
						}
						time.Sleep(10 * time.Minute)
						if err := r.Context().Err(); err != nil {
							t.Errorf("the request ended while the file was saved: %v", err)
						}
					}, 50*time.Second, head+strings.Repeat("x", 9000), strings.Repeat("y", 9000), "\r\n--b--\r\n")
					if status != http.StatusOK || err != nil {
						t.Errorf("answer = %d, %v", status, err)
					}
				})
			})
			t.Run("a silent client", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					status, err := uploadOver(t, http2, func(w http.ResponseWriter, r *http.Request) {
						_, err := readUpload(w, r, httpserver.MultipartLimits{StallTimeout: 5 * time.Second})
						if waited := time.Since(start); uploadReason(err) != httpserver.MultipartStalled || waited != 5*time.Second {
							t.Errorf("after %v: %v, want stalled after 5s", waited, err)
						}
						if ended := r.Context().Err() != nil; ended == http2 {
							t.Errorf("after the stall the request's context has ended: %v; the page says it has on HTTP/1 only", ended)
						}
						w.WriteHeader(http.StatusRequestTimeout)
					}, 0, head+"fi", "")
					if status != http.StatusRequestTimeout || err != nil {
						t.Errorf("answer = %d, %v", status, err)
					}
				})
			})
			t.Run("a client silent between two parts", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					status, err := uploadOver(t, http2, func(w http.ResponseWriter, r *http.Request) {
						got, err := readUpload(w, r, httpserver.MultipartLimits{StallTimeout: 20 * time.Second})
						if len(got) != 1 || uploadReason(err) != httpserver.MultipartStalled {
							t.Errorf("read %q and %v, want one file and stalled", got, err)
						}
						w.WriteHeader(http.StatusRequestTimeout)
					}, 0, uploadPart("files", "a.png", "first")+"--b\r\nContent-", "")
					if waited := time.Since(start); status != http.StatusRequestTimeout || err != nil || waited > 22*time.Second {
						t.Errorf("answer = %d, %v after %v, want it after 20s", status, err, waited)
					}
				})
			})
			t.Run("a refused part and a silent client", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					status, err := uploadOver(t, http2, func(w http.ResponseWriter, r *http.Request) {
						_, err := readUpload(w, r, httpserver.MultipartLimits{Fields: []string{"file"}})
						if uploadReason(err) != httpserver.MultipartUnexpectedField {
							t.Errorf("read = %v, want unexpected_field", err)
						}
						w.WriteHeader(http.StatusBadRequest)
						_ = http.NewResponseController(w).Flush()
					}, 0, head+"fi", "")
					if waited := time.Since(start); status != http.StatusBadRequest || err != nil || waited > time.Minute+time.Second {
						t.Errorf("answer = %d, %v after %v", status, err, waited)
					}
				})
			})
			t.Run("an answer inside the loop and a silent client", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					status, err := uploadOver(t, http2, func(w http.ResponseWriter, r *http.Request) {
						for range httpserver.MultipartParts(w, r, httpserver.MultipartLimits{}) {
							w.WriteHeader(http.StatusInsufficientStorage)
							_ = http.NewResponseController(w).Flush()
							return
						}
					}, 0, head+"fi", "")
					if waited := time.Since(start); status != http.StatusInsufficientStorage || err != nil || waited > time.Minute+time.Second {
						t.Errorf("answer = %d, %v after %v", status, err, waited)
					}
				})
			})
			t.Run("refused by its length and a silent client", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					status, err := uploadOver(t, http2, func(w http.ResponseWriter, r *http.Request) {
						if _, err := readUpload(w, r, httpserver.MultipartLimits{MaxBytes: 100}); uploadReason(err) != httpserver.MultipartTooLarge {
							t.Errorf("read = %v, want too_large", err)
						}
						w.WriteHeader(http.StatusRequestEntityTooLarge)
					}, 0, head+"fi", "")
					if waited := time.Since(start); status != http.StatusRequestEntityTooLarge || err != nil || waited > time.Minute+time.Second {
						t.Errorf("answer = %d, %v after %v", status, err, waited)
					}
				})
			})
			t.Run("a refused form that has arrived and a long answer", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					if status, err := uploadOver(t, http2, func(w http.ResponseWriter, r *http.Request) {
						if _, err := readUpload(w, r, httpserver.MultipartLimits{Fields: []string{"file"}}); uploadReason(err) != httpserver.MultipartUnexpectedField {
							t.Errorf("read = %v, want unexpected_field", err)
						}
						time.Sleep(10 * time.Minute)
						if err := r.Context().Err(); err != nil {
							t.Errorf("the request ended while it was answered: %v", err)
						}
					}, 0, uploadPart("files", "a.png", "first")+"--b--\r\n"); status != http.StatusOK || err != nil {
						t.Errorf("answer = %d, %v", status, err)
					}
				})
			})
			t.Run("no form and a long answer", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					if status, err := uploadOver(t, http2, func(w http.ResponseWriter, r *http.Request) {
						r.Header.Set("Content-Type", "text/plain")
						if _, err := readUpload(w, r, httpserver.MultipartLimits{}); uploadReason(err) != httpserver.MultipartNotMultipart {
							t.Errorf("read = %v, want not_multipart", err)
						}
						time.Sleep(10 * time.Minute)
						if err := r.Context().Err(); err != nil {
							t.Errorf("the request ended while it was answered: %v", err)
						}
					}, 0); status != http.StatusOK || err != nil {
						t.Errorf("answer = %d, %v", status, err)
					}
				})
			})
			t.Run("no body and a long answer", func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					if status, err := uploadOver(t, http2, func(w http.ResponseWriter, r *http.Request) {
						if _, err := readUpload(w, r, httpserver.MultipartLimits{}); uploadReason(err) != httpserver.MultipartMalformed {
							t.Errorf("read = %v, want malformed", err)
						}
						time.Sleep(10 * time.Minute)
						if err := r.Context().Err(); err != nil {
							t.Errorf("the request ended while it was answered: %v", err)
						}
					}, 0); status != http.StatusOK || err != nil {
						t.Errorf("answer = %d, %v", status, err)
					}
				})
			})
		})
	}
}

func TestMultipartParts_connectionEnds(t *testing.T) {
	t.Parallel()
	seen := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := readUpload(w, r, httpserver.MultipartLimits{})
		seen <- err
	}))
	defer srv.Close()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: app.example\r\nContent-Length: 500\r\nContent-Type: "+uploadType+"\r\n\r\n"+uploadPart("files", "a.png", "first")); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if err := <-seen; uploadReason(err) != httpserver.MultipartCutOff {
		t.Errorf("read = %v, want cut_off", err)
	}
}

func FuzzMultipartParts(f *testing.F) {
	f.Add([]byte(uploadPart("files", "a.png", "first")+"--b--\r\n"), int16(200), int8(1))
	f.Add([]byte(uploadPart("files", "a.png", "first")+uploadPart("dir", "", "x")+"--b--"), int16(90), int8(1))
	f.Add([]byte("--b\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n=41=\r\n--b--"), int16(0), int8(0))
	f.Fuzz(func(t *testing.T, body []byte, maxBytes int16, maxParts int8) {
		r := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		r.Header.Set("Content-Type", uploadType)
		r.ContentLength = -1
		limits := httpserver.MultipartLimits{MaxBytes: int64(maxBytes), MaxParts: int(maxParts)}
		var parts int
		var size int64
		for part, err := range httpserver.MultipartParts(httptest.NewRecorder(), r, limits) {
			if err != nil {
				if part != nil || uploadReason(err) == "" {
					t.Fatalf("the end is %v, %v", part, err)
				}
				break
			}
			n, err := io.Copy(io.Discard, part)
			if err != nil && uploadReason(err) == "" {
				t.Fatalf("a part's error = %v", err)
			}
			size += n
			parts++
		}
		if maxBytes > 0 && size > int64(maxBytes) || maxParts > 0 && parts > int(maxParts) {
			t.Errorf("%d bytes in %d parts passed the limits %d and %d", size, parts, maxBytes, maxParts)
		}
	})
}
