package acceptance

import (
	"net/http"
	"testing"
)

// The pinned public schema advertises pro_bono on MatterWrite, but both create
// and PATCH ignore it. Keep the flag pending; use the supported billing type.
func TestStaffCoreProBonoFlagGap(t *testing.T) {
	k := installed(t)
	r := k.Admin.Must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "Sample v. Placeholder", "practice_area_id": k.PracticeArea, "billing_type": "pro_bono", "pro_bono": true, "opened_on": "2026-12-08"})
	if r.JSON["billing_type"] != "pro_bono" {
		t.Fatal("supported pro bono billing type was not stored")
	}
	if r.JSON["pro_bono"] != false {
		t.Fatal("core now writes the pro bono flag; remove its pending entry and wire it in staff intake")
	}
	p := k.Admin.Must(http.StatusOK, "PATCH", "/api/v1/matters/"+k.id(r), map[string]any{"pro_bono": true})
	if p.JSON["pro_bono"] != false {
		t.Fatal("core now patches the pro bono flag; remove its pending entry and wire it in staff intake")
	}
}
