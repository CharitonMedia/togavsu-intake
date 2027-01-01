package intake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Website statistics. A firm that counts its website's visitors in Umami can have it told
// when someone starts online intake and when one pays, and which page of the website they came
// from. It is off until the firm enters the server and the website's ID. It never names the
// person: no contact details, no case, no address they came from, no record or payment number.

const (
	statisticsStart, statisticsBooked = "intake-start", "intake-booked"
	// statisticsPage is the page an event belongs to when no page of the website is known.
	statisticsPage = "/intake/"
	// Statistics servers drop what looks like a robot, which a bare product name does.
	statisticsAgent    = "Togavsu-Intake/1.0 (website statistics)"
	statisticsCurrency = "USD"
)

var (
	pageCode     = regexp.MustCompile(`^[0-9a-f]{24}$`)
	sitemapPages = regexp.MustCompile(`<loc>\s*(https://[^<\s]+?)\s*</loc>`)
)

// websitePages turns the code a link carries into the page it was on. The code is the start
// of the SHA-256 of the page's path, so a link never spells out what someone was reading.
type websitePages struct {
	mu    sync.Mutex
	from  string
	at    time.Time
	paths map[string]string
}

// articleOf keeps the code only where the firm uses it.
func (s *Server) articleOf(ctx context.Context, code string) string {
	if !pageCode.MatchString(code) {
		return ""
	}
	if st, err := s.settings(ctx); err != nil || st["statistics_address"] == "" || st["statistics_sitemap"] == "" {
		return ""
	}
	return code
}

// tellStatistics sends one event on its own time, so a visitor never waits for it and a
// server that is down loses nothing but the count. Cents is zero for an intake that started.
func (s *Server) tellStatistics(ctx context.Context, name, code string, cents int) {
	st, err := s.settings(ctx)
	if err != nil || previewNonce(ctx) != "" {
		return
	}
	host, site := statisticsHost(st["statistics_address"]), strings.TrimSpace(st["statistics_site_id"])
	if host == "" || site == "" {
		return
	}
	go func(ctx context.Context) {
		if err := s.sendStatistics(ctx, host, site, webAddress(st["statistics_sitemap"]), name, code, cents); err != nil {
			s.c.Log.Printf("intake: website statistics were not sent: %v", err)
		}
	}(context.WithoutCancel(ctx))
}

// statisticsHost reads what the core allows in such a setting: a name, or an https address.
func statisticsHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return ""
	}
	return u.Host
}

func (s *Server) sendStatistics(ctx context.Context, host, site, sitemap, name, code string, cents int) error {
	page := s.websitePage(ctx, sitemap, code)
	data := map[string]any{"source": "unattributed"}
	if page != "" {
		data["source"] = "article"
	}
	if cents > zero {
		data["fee"], data["currency"] = float64(cents)/float64(hundred), statisticsCurrency
	}
	payload := map[string]any{"website": site, "url": firstNonEmpty(page, statisticsPage), "name": name, "data": data}
	if u, err := url.Parse(sitemap); err == nil && u.Host != "" {
		payload["hostname"] = u.Host
	}
	raw, err := json.Marshal(map[string]any{"type": "event", "payload": payload})
	if err != nil {
		return err
	}
	said, err := s.website(ctx, time.Duration(five)*time.Second, http.MethodPost, "https://"+host+"/api/send", raw, int64(thousand))
	if err != nil {
		return err
	}
	if bytes.Contains(said, []byte(`"beep"`)) {
		return fmt.Errorf("the statistics server took Intake for a robot")
	}
	return nil
}

// websitePage is empty for a code that is on no page of the website. It reads the sitemap
// again at most once an hour, for a page the firm published since.
func (s *Server) websitePage(ctx context.Context, sitemap, code string) string {
	if sitemap == "" || !pageCode.MatchString(code) {
		return ""
	}
	p := &s.pages
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.from != sitemap {
		p.from, p.at, p.paths = sitemap, time.Time{}, map[string]string{}
	}
	if page, known := p.paths[code]; known || s.now().Sub(p.at) < time.Hour {
		return page
	}
	p.at = s.now()
	raw, err := s.website(ctx, time.Duration(three)*time.Second, http.MethodGet, sitemap, nil, int64(eight*mbBytes))
	if err != nil {
		s.c.Log.Printf("intake: the website's sitemap was not read: %v", err)
		return ""
	}
	home, err := url.Parse(sitemap)
	if err != nil {
		return ""
	}
	for _, found := range sitemapPages.FindAllSubmatch(raw, -one) {
		if u, err := url.Parse(string(found[one])); err == nil && u.Host == home.Host && u.RawQuery == "" {
			path := firstNonEmpty(u.EscapedPath(), "/")
			sum := sha256.Sum256([]byte(path))
			p.paths[hex.EncodeToString(sum[:ten+two])] = path
		}
	}
	return p.paths[code]
}

// website calls a server outside Togavsu. It follows no redirect, which would take the call
// somewhere the firm didn't enter.
func (s *Server) website(ctx context.Context, wait time.Duration, method, to string, body []byte, most int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, to, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", statisticsAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := *s.c.Web
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("%s answered %d", req.URL.Host, res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, most))
}
