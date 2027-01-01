package acceptance

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// unreadCalendar answers firm occupancy the way the core does when a connected Google
// or Outlook calendar can't be read.
type unreadCalendar struct{ on atomic.Bool }

func (u *unreadCalendar) RoundTrip(r *http.Request) (*http.Response, error) {
	if u.on.Load() && r.URL.Path == "/api/v1/calendar-events" && r.URL.Query().Get("view") == "occupancy" {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Content-Type": {"application/problem+json"}},
			Body: io.NopCloser(strings.NewReader(`{"code":"calendar_unavailable","detail":"A connected calendar can't be read right now, so no times can be offered.","status":503}`)), Request: r}, nil
	}
	return http.DefaultTransport.RoundTrip(r)
}

// While a connected calendar can't be read, nobody is offered a time, and a visitor who
// already picked one isn't charged for it.
func TestNoTimesAndNoChargeWhileACalendarCantBeRead(t *testing.T) {
	k := newKit(t)
	unread := &unreadCalendar{}
	k.coreHTTP = &http.Client{Transport: unread}
	k.Install(k.signed)
	k.ApproveAll("intake")
	k.firm()
	k.enablePublic()
	ctl := &payCtl{}
	k.installProcessor(ctl)
	p := k.public("SyntheticUnread/2027")
	p.start()
	lead := k.str(k.want(p.lead(k.email("unread"), k.phone(), "Avery", "Sample"), http.StatusCreated), "lead_id")
	k.publicBook(p, lead)
	matters, payments := k.matters(), k.payments()

	unread.on.Store(true)
	staff := k.want(k.do(coretest.Staff, "GET", "/api/slots", "", nil), http.StatusServiceUnavailable)
	if k.code(staff) != "calendar_unavailable" || !strings.Contains(staff.Body, "Connected calendars") {
		t.Fatalf("staff aren't told why there are no times: %s", staff.Body)
	}
	visitor := k.want(p.do("GET", "/p/intake/api/public/slots?format=video&step_token="+p.tok, nil), http.StatusServiceUnavailable)
	if strings.Contains(visitor.Body, `"slots"`) {
		t.Fatalf("times offered from a calendar nobody could read: %s", visitor.Body)
	}
	token := fakeCardToken(t)
	refused := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token)), http.StatusServiceUnavailable)
	if k.code(refused) != "calendar_unavailable" || ctl.processor.Charges() != 0 || k.matters() != matters || k.payments() != payments {
		t.Fatalf("charged or opened a matter for a time nobody could check: %s", refused.Body)
	}

	unread.on.Store(false)
	paid := k.want(p.do("POST", "/p/intake/api/public/pay", reviewFixPay(p, lead, token)), http.StatusCreated)
	if paid.JSON["paid"] != true || ctl.processor.Charges() != 1 || k.payments() != payments+1 {
		t.Fatalf("the same visitor couldn't finish once the calendar came back: %s", paid.Body)
	}
}
