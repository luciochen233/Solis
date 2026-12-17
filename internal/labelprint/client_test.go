package labelprint_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"Solis/internal/labelprint"
	"Solis/internal/labelprint/fakeservice"
)

const (
	testKey  = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	otherKey = "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8"
)

// clock is a time source the test moves by hand.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// start runs a fake service and returns it with a client for it. wrap, when
// given, sits between the two and may change what travels.
func start(t *testing.T, key string, wrap func(http.Handler) http.Handler) (*fakeservice.Service, *labelprint.Client, *clock) {
	t.Helper()
	service := fakeservice.New("solis", testKey)
	var handler http.Handler = service
	if wrap != nil {
		handler = wrap(service)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client, err := labelprint.New(srv.URL+"/", "solis", key)
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{now: time.Unix(1797500000, 0)}
	service.Now = clk.Now
	labelprint.SetClock(client, clk.Now)
	return service, client, clk
}

func oneEntry() labelprint.Request {
	return labelprint.Request{Entries: []labelprint.Entry{{"name": "Nikon Z8", "qr": "https://luci.ooo/borp8o6f", "note": "camera body"}}, Copies: 1}
}

func TestDescribePreviewPrintJob(t *testing.T) {
	service, client, _ := start(t, testKey, nil)
	ctx := context.Background()

	d, err := client.Describe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d.App.ID != "solis" || len(d.Fields) != 3 || !d.Printer.Online || d.Printer.Paper == nil || d.Limits.MaxCopies != 10 {
		t.Fatalf("describe: %+v", d)
	}
	if f, ok := d.Field("note"); !ok || f.MaxChars != 60 || f.Kind != "text" {
		t.Errorf("note field: %+v %v", f, ok)
	}

	preview, err := client.Preview(ctx, oneEntry())
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Pages) != 1 || preview.Pages[0].Px != [2]int{384, 240} || len(preview.Jobs) != 0 {
		t.Fatalf("preview: %+v", preview)
	}

	long := oneEntry()
	long.Entries[0]["note"] = strings.Repeat("n", 61)
	preview, err = client.Preview(ctx, long)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.Warnings) != 1 || preview.Warnings[0].Code != "truncated" || preview.Warnings[0].Entry == nil || *preview.Warnings[0].Entry != 0 {
		t.Fatalf("warnings: %+v", preview.Warnings)
	}

	printed, err := client.Print(ctx, oneEntry())
	if err != nil {
		t.Fatal(err)
	}
	if len(printed.Jobs) != 1 || printed.Jobs[0].Status != labelprint.JobQueued {
		t.Fatalf("print: %+v", printed.Jobs)
	}
	var statuses []string
	for i := 0; i < 5; i++ {
		job, err := client.Job(ctx, printed.Jobs[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		statuses = append(statuses, job.Status)
		if job.Finished() {
			break
		}
	}
	if got := strings.Join(statuses, ","); got != "printing,done" {
		t.Errorf("job went %s", got)
	}

	// What the service opened is exactly what was sent, and a preview never
	// carries a request id.
	var sent labelprint.Request
	calls := service.Calls()
	if err := json.Unmarshal(calls[1].Body, &sent); err != nil || calls[1].Op != "preview" || sent.Entries[0]["qr"] != "https://luci.ooo/borp8o6f" || sent.RequestID != "" {
		t.Errorf("service saw %s %s", calls[1].Op, calls[1].Body)
	}
}

func TestDescribeIsCachedForAMinute(t *testing.T) {
	service, client, clk := start(t, testKey, nil)
	ctx := context.Background()
	describes := func() (n int) {
		for _, c := range service.Calls() {
			if c.Op == "describe" {
				n++
			}
		}
		return n
	}

	for i := 0; i < 3; i++ {
		if _, err := client.Describe(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if describes() != 1 {
		t.Fatalf("%d describe calls within a minute, want 1", describes())
	}
	clk.Add(61 * time.Second)
	if _, err := client.Describe(ctx); err != nil || describes() != 2 {
		t.Fatalf("after a minute: %d calls (%v), want 2", describes(), err)
	}
	client.Forget()
	if _, err := client.Describe(ctx); err != nil || describes() != 3 {
		t.Fatalf("after Forget: %d calls (%v), want 3", describes(), err)
	}

	// A refusal means the remembered description may be stale (the printer
	// went away): the next Describe asks again.
	service.SetOnline(false)
	_, err := client.Print(ctx, oneEntry())
	var refused *labelprint.ServiceError
	if !errors.As(err, &refused) || refused.Code != labelprint.CodePrinterOffline || refused.Message == "" {
		t.Fatalf("print while offline: %v", err)
	}
	if d, err := client.Describe(ctx); err != nil || d.Printer.Online || describes() != 4 {
		t.Fatalf("describe after a refusal: %+v %v, %d calls", d, err, describes())
	}
}

func TestPrintWithTheSameRequestIDPrintsOnce(t *testing.T) {
	_, client, _ := start(t, testKey, nil)
	req := oneEntry()
	req.RequestID = "abc"
	first, err := client.Print(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	again, err := client.Print(context.Background(), req)
	if err != nil || again.Jobs[0].ID != first.Jobs[0].ID {
		t.Fatalf("second print: %+v %v, want job %s again", again, err, first.Jobs[0].ID)
	}
}

func TestServiceErrors(t *testing.T) {
	_, client, _ := start(t, testKey, nil)
	_, err := client.Preview(context.Background(), labelprint.Request{Entries: []labelprint.Entry{{"note": "no name"}}, Copies: 1})
	var refused *labelprint.ServiceError
	if !errors.As(err, &refused) || refused.Code != "missing_field" {
		t.Fatalf("missing name: %v", err)
	}
	if _, err := client.Job(context.Background(), "nope"); !errors.As(err, &refused) || refused.Code != "bad_request" {
		t.Fatalf("unknown job: %v", err)
	}
}

func TestWrongKeyAndClockAreUnauthorized(t *testing.T) {
	_, client, _ := start(t, otherKey, nil)
	if _, err := client.Describe(context.Background()); !errors.Is(err, labelprint.ErrUnauthorized) {
		t.Fatalf("wrong key: %v", err)
	}

	service, client, clk := start(t, testKey, nil)
	service.Now = func() time.Time { return clk.Now().Add(121 * time.Second) }
	if _, err := client.Describe(context.Background()); !errors.Is(err, labelprint.ErrUnauthorized) {
		t.Fatalf("clock two minutes off: %v", err)
	}
}

// A request that is sent a second time, byte for byte, is refused: the
// service remembers nonces. (The client never does this; a recorder does.)
func TestReplayedRequestIsRefused(t *testing.T) {
	var recorded []byte
	var service *fakeservice.Service
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			recorded, _ = io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(recorded))
			next.ServeHTTP(w, r)
		})
	}
	service, client, _ := start(t, testKey, wrap)
	if _, err := client.Print(context.Background(), oneEntry()); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"print", "preview"} { // the same box, and the same box against another operation
		rec := httptest.NewRecorder()
		service.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/apps/v1/"+op, bytes.NewReader(recorded)))
		if rec.Code != http.StatusUnauthorized || rec.Body.Len() != 0 {
			t.Errorf("replay against %s: %d %q, want a bare 401", op, rec.Code, rec.Body.String())
		}
	}
}

// An answer that was changed on the way, or that answers another request,
// must not be believed.
func TestTamperedAnswersAreRejected(t *testing.T) {
	answerWith := func(change func(env map[string]any, status *int)) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec := httptest.NewRecorder()
				next.ServeHTTP(rec, r)
				var env map[string]any
				_ = json.Unmarshal(rec.Body.Bytes(), &env)
				status := rec.Code
				change(env, &status)
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(env)
			})
		}
	}
	var earlier map[string]any
	cases := map[string]func(env map[string]any, status *int){
		"box changed": func(env map[string]any, _ *int) {
			box := env["box"].(string)
			flipped := "A"
			if box[0] == 'A' {
				flipped = "B"
			}
			env["box"] = flipped + box[1:]
		},
		"time changed":    func(env map[string]any, _ *int) { env["ts"] = env["ts"].(float64) + 1 },
		"version changed": func(env map[string]any, _ *int) { env["v"] = 2 },
		"answer to an earlier request": func(env map[string]any, _ *int) {
			if earlier == nil {
				earlier = map[string]any{}
				for k, v := range env {
					earlier[k] = v
				}
				return
			}
			for k, v := range earlier {
				env[k] = v
			}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			_, client, _ := start(t, testKey, answerWith(change))
			if name == "answer to an earlier request" {
				if _, err := client.Preview(context.Background(), oneEntry()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := client.Preview(context.Background(), oneEntry()); !errors.Is(err, labelprint.ErrBadAnswer) {
				t.Fatalf("got %v, want ErrBadAnswer", err)
			}
		})
	}
}

func TestTransportAndStatusErrors(t *testing.T) {
	// Nothing listens.
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	client, err := labelprint.New(url, "solis", testKey)
	if err != nil {
		t.Fatal(err)
	}
	var transport *labelprint.TransportError
	if _, err := client.Describe(context.Background()); !errors.As(err, &transport) {
		t.Fatalf("closed port: %v", err)
	}

	// The caller's deadline is honoured.
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(300 * time.Millisecond):
		}
	}))
	defer slow.Close()
	client, _ = labelprint.New(slow.URL, "solis", testKey)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := client.Describe(ctx); !errors.As(err, &transport) {
		t.Fatalf("slow service: %v", err)
	}

	// Statuses other than 200 and 401, a redirect (never followed), an
	// answer that is not an envelope, and one that is too large.
	var redirected bool
	for name, handler := range map[string]http.HandlerFunc{
		"429": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTooManyRequests) },
		"302": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/elsewhere" {
				redirected = true
			}
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		},
		"not json": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"too large": func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write(bytes.Repeat([]byte("x"), 4<<20+1))
		},
	} {
		srv := httptest.NewServer(handler)
		client, _ := labelprint.New(srv.URL, "solis", testKey)
		_, err := client.Describe(context.Background())
		var status *labelprint.StatusError
		switch name {
		case "429":
			if !errors.As(err, &status) || status.Code != http.StatusTooManyRequests {
				t.Errorf("%s: %v", name, err)
			}
		case "302":
			if !errors.As(err, &status) || status.Code != http.StatusFound || redirected {
				t.Errorf("%s: %v (followed: %v)", name, err, redirected)
			}
		default:
			if !errors.Is(err, labelprint.ErrBadAnswer) {
				t.Errorf("%s: %v", name, err)
			}
		}
		srv.Close()
	}
}

func TestNewRejectsABadKey(t *testing.T) {
	if _, err := labelprint.New("http://127.0.0.1:1", "solis", "not-a-key"); err == nil {
		t.Fatal("a bad key was accepted")
	}
}
