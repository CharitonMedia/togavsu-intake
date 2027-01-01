package acceptance

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// outside stands in for the firm's statistics server and website.
type outside struct {
	mu     sync.Mutex
	events []map[string]any
	maps   int
	down   bool
}

func (o *outside) RoundTrip(r *http.Request) (*http.Response, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	status, body := http.StatusNotFound, ""
	switch r.Method + " " + r.URL.String() {
	case "GET https://example.com/post-sitemap.xml":
		o.maps++
		status, body = http.StatusOK, `<urlset><url><loc>https://example.com/sample-article/</loc></url><url><loc>https://elsewhere.example/other/</loc></url></urlset>`
	case "POST https://stats.example.com/api/send":
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var event map[string]any
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, err
		}
		o.events = append(o.events, event)
		status, body = http.StatusOK, `{"cache":"sample"}`
		if o.down {
			status = http.StatusInternalServerError
		}
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func (o *outside) wait(t *testing.T, n int) []map[string]any {
	t.Helper()
	for range 100 {
		o.mu.Lock()
		got := append([]map[string]any(nil), o.events...)
		o.mu.Unlock()
		if len(got) == n {
			return got
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the statistics server heard %d events, not %d", len(o.events), n)
	return nil
}

func codeOf(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:12])
}

// A firm's own website statistics hear that an intake started and was paid, and from which
// page, and nothing about the person. It is off until the firm enters the server.
func TestWebsiteStatistics(t *testing.T) {
	k := newKit(t)
	out := &outside{}
	k.web = &http.Client{Transport: out}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	k.LawPay.Configure()
	k.coreFees(true, 16300, 42700)
	k.setSetting("public_rate_per_minute", "200")
	start := func(mail, article string) (*pub, string) {
		p := k.public("statistics-" + mail)
		p.start()
		lead := k.want(p.do("POST", "/p/intake/api/public/lead", map[string]any{"step_token": p.tok, "first_name": "Avery", "last_name": "Sample", "email": k.email(mail), "phone": k.phone(), "consent": true, "practice_area_id": k.PracticeArea, "situation": "A private sample question.", "others": []string{"Riley Placeholder"}, "article": article}), 201)
		p.tok = k.str(lead, "step_token")
		return p, k.str(lead, "lead_id")
	}
	_, off := start("statsoff", codeOf("/sample-article/"))
	if got := k.moduleString(`SELECT payload_json FROM leads WHERE id=$1`, off); strings.Contains(got, codeOf("/sample-article/")) {
		t.Fatal("keeps where someone came from while statistics are off")
	}
	k.setSetting("statistics_address", "stats.example.com")
	k.setSetting("statistics_site_id", "sample-site")
	k.setSetting("statistics_sitemap", "https://example.com/post-sitemap.xml")

	p, lead := start("statson", codeOf("/sample-article/"))
	got := out.wait(t, 1)[0]["payload"].(map[string]any)
	if got["website"] != "sample-site" || got["hostname"] != "example.com" || got["url"] != "/sample-article/" || got["name"] != "intake-start" || got["data"].(map[string]any)["source"] != "article" {
		t.Fatal(got)
	}
	date, clock := k.bookable(false)
	booked := k.want(p.do("POST", "/p/intake/api/public/book", map[string]any{"step_token": p.tok, "lead_id": lead, "date": date, "time": clock, "format": "in_person"}), 200)
	p.tok = k.str(booked, "step_token")
	k.want(p.do("POST", "/p/intake/api/public/pay", map[string]any{"step_token": p.tok, "lead_id": lead, "method": "card", "payment_token": fakeCardToken(t), "amount_cents": 16300}), 201)
	events := out.wait(t, 2)
	got = events[1]["payload"].(map[string]any)
	if data := got["data"].(map[string]any); got["name"] != "intake-booked" || got["url"] != "/sample-article/" || data["fee"] != float64(163) || data["currency"] != "USD" {
		t.Fatal(got)
	}
	raw, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"Avery", "Sample", "Riley", "private", lead, k.email("statson"), k.PracticeArea} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("the statistics server was told %q: %s", private, raw)
		}
	}

	// An unknown page, or none, still counts, without reading the sitemap each time. A
	// server that is down stops nobody.
	start("statsother", codeOf("/other/"))
	start("statsnone", "not a code")
	for _, e := range out.wait(t, 4)[2:] {
		if e["payload"].(map[string]any)["url"] != "/intake/" {
			t.Fatal(e)
		}
	}
	out.mu.Lock()
	maps := out.maps
	out.down = true
	out.mu.Unlock()
	if maps != 1 {
		t.Fatal("read the sitemap", maps, "times")
	}
	start("statsdown", "")
	out.wait(t, 5)
}
