package httpapi

import "testing"

func TestTravelActionsRequireSessionOriginAndValidatedBody(t *testing.T) {
	s := newSite(t)
	endpoint := "/api/action"
	check := `{"kind":"connection_check"}`
	code, _, _ := s.request(t, "POST", endpoint, check, "", s.server.URL)
	if code != 401 {
		t.Fatalf("unauthenticated probe %d", code)
	}
	csrf := s.login(t)
	code, _, _ = s.request(t, "POST", endpoint, check, csrf, "https://unrelated.invalid")
	if code != 403 {
		t.Fatalf("cross origin probe %d", code)
	}
	for _, v := range []struct {
		body string
		code int
	}{
		{check, 202},
		{`{"kind":"connection_explain","check_id":"1234567890abcdef1234567890abcdef"}`, 202},
		{`{"kind":"alert_settings","alert":{"threshold_mb":500,"sms_enabled":false}}`, 202},
		{`{"kind":"connection_check","alert":{"threshold_mb":500}}`, 400},
		{`{"kind":"connection_explain","check_id":"arbitrary"}`, 400},
		{`{"kind":"reboot","alert":{"threshold_mb":500}}`, 400},
	} {
		code, _, _ := s.request(t, "POST", endpoint, v.body, csrf, s.server.URL)
		if code != v.code {
			t.Errorf("%s: got %d want %d", v.body, code, v.code)
		}
	}
}
