package notifications

import "testing"

func TestFCMService_ResolveProjectIDFromServiceAccount(t *testing.T) {
	svc := NewFCMService(nil, FCMConfig{
		ServiceAccountJSON: `{"project_id":"sa-project-123"}`,
	}, nil)
	if got := svc.resolveProjectID(); got != "sa-project-123" {
		t.Fatalf("resolveProjectID() = %q, want sa-project-123", got)
	}

	cfgSvc := NewFCMService(nil, FCMConfig{ProjectID: "cfg-project"}, nil)
	if got := cfgSvc.resolveProjectID(); got != "cfg-project" {
		t.Fatalf("resolveProjectID() = %q, want cfg-project", got)
	}

	if got := NewFCMService(nil, FCMConfig{}, nil).resolveProjectID(); got != "" {
		t.Fatalf("empty config resolveProjectID() = %q, want empty", got)
	}
}
