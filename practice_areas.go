package intake

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// Directory calls keep the core public step. Staff status checks use the module
// service principal, so they exercise the same approved directory permission.
func (s *Server) activePracticeAreas(ctx context.Context) ([]practiceArea, error) {
	return listAll[practiceArea](ctx, s, "/api/v1/practice-areas", url.Values{"active": {"true"}}, "")
}

func (s *Server) validatePublicPracticeArea(ctx context.Context, id string) error {
	if id == "" {
		return unprocessable("Please choose what you'd like help with.", nil)
	}
	var area practiceArea
	if err := s.call(ctx, http.MethodGet, "/api/v1/practice-areas/"+url.PathEscape(id), "", nil, &area); err != nil {
		if isStatus(err, http.StatusNotFound) {
			return unprocessable("We can't take that one online right now. Please choose another, or call us.", nil)
		}
		return err
	}
	if !area.Active {
		return unprocessable("We can't take that one online right now. Please choose another, or call us.", nil)
	}
	return nil
}

// unsureArea is where a visitor who doesn't say what they need help with goes. It is empty
// when the firm asks everyone to choose.
func (s *Server) unsureArea(ctx context.Context) (string, error) {
	st, err := s.settings(ctx)
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(st["area_when_unsure"])
	if name == "" {
		return "", nil
	}
	areas, err := s.activePracticeAreas(ctx)
	if err != nil {
		return "", err
	}
	for _, a := range areas {
		if strings.EqualFold(a.Name, name) {
			return a.ID, nil
		}
	}
	return "", nil
}

type intakeSettingsStatus struct {
	PracticeAreasAvailable bool        `json:"practice_areas_available"`
	Message                string      `json:"message"`
	ConsultFees            consultFees `json:"consult_fees"`
	ConsultFeesAvailable   bool        `json:"consult_fees_available"`
	ConsultFeesMessage     string      `json:"consult_fees_message"`
}

func (s *Server) settingsStatus(ctx context.Context) (intakeSettingsStatus, error) {
	areas, err := s.activePracticeAreas(ctx)
	if err != nil {
		return intakeSettingsStatus{}, err
	}
	status := intakeSettingsStatus{PracticeAreasAvailable: len(areas) > zero, Message: "Active practice areas are available for online intake."}
	if !status.PracticeAreasAvailable {
		status.Message = "Online intake is unavailable because the firm has no active practice areas. Ask an admin to activate a practice area in core."
	}
	status.ConsultFees, err = s.consultFees(ctx, "")
	status.ConsultFeesAvailable = err == nil
	if err != nil {
		status.ConsultFeesMessage = "Consultation fees are unavailable. Check Admin > Payments or try again."
	}
	return status, nil
}

func (s *Server) settingsStatusAPI(w http.ResponseWriter, r *http.Request, v viewer) {
	status, err := s.settingsStatus(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request, v viewer) {
	status, err := s.settingsStatus(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	data := s.formPageData(r, v, "Intake settings")
	data["DirectoryMessage"] = status.Message
	data["ChargingEnabled"] = status.ConsultFees.Enabled
	data["FeesAvailable"] = status.ConsultFeesAvailable
	data["FeesMessage"] = status.ConsultFeesMessage
	if data["ClientAreas"], err = s.clientAreas(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	if data["ClientWords"], err = s.clientWordPages(r.Context()); err != nil {
		s.fail(w, r, err)
		return
	}
	data["StandardFee"], data["EmergencyFee"] = "Not set", "Not set"
	if status.ConsultFees.Standard != nil {
		data["StandardFee"] = money(*status.ConsultFees.Standard)
	}
	if status.ConsultFees.Emergency != nil {
		data["EmergencyFee"] = money(*status.ConsultFees.Emergency)
	}
	if !status.ConsultFeesAvailable {
		data["StandardFee"], data["EmergencyFee"] = "Unavailable", "Unavailable"
	}
	if v.admin() {
		settings, err := s.settings(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		data["Settings"] = settings
	}
	s.renderScreen(w, r, v, http.StatusOK, "settings", layoutSettings, r.URL.Path, data, false)
}
