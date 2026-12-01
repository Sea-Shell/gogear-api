package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
)

// useBuildVersion sets the embedded build version for one test, as the
// linker's -X main.appVersion would, and restores it afterwards.
func useBuildVersion(t *testing.T, v string) {
	t.Helper()
	prev := appVersion
	appVersion = v
	t.Cleanup(func() { appVersion = prev })
}

func getHealth(t *testing.T) map[string]any {
	t.Helper()
	r, _, _ := wiredRouter(t)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /health = %d, want 200: %s", w.Code, w.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("GET /health is not a JSON object: %v: %s", err, w.Body)
	}
	return body
}

// BR-039 AC-1: the release tag compiled into the build is the reported
// version, including its v prefix, through the real router wiring.
func TestHealth_ReportsEmbeddedReleaseVersion(t *testing.T) {
	useBuildVersion(t, "v4.13.0")
	if got := getHealth(t)["version"]; got != "v4.13.0" {
		t.Fatalf("version = %v, want v4.13.0", got)
	}
}

// BR-039 AC-2: a build with no assigned release version reports "dev". The
// test binary is not linked with -X, so this is the compiled-in default.
func TestHealth_DevelopmentBuildReportsDev(t *testing.T) {
	if got := getHealth(t)["version"]; got != "dev" {
		t.Fatalf("version = %v, want dev for a build without an assigned version", got)
	}
}

// BR-039 AC-2: an empty embedded version (for example a build argument passed
// as empty) is "dev", never an empty or missing value.
func TestHealth_EmptyEmbeddedVersionReportsDev(t *testing.T) {
	useBuildVersion(t, "")
	if got := getHealth(t)["version"]; got != "dev" {
		t.Fatalf("version = %v, want dev for an empty embedded version", got)
	}
}

// BR-039 AC-1: launch-time settings cannot replace the embedded version.
func TestHealth_LaunchSettingsDoNotChangeVersion(t *testing.T) {
	useBuildVersion(t, "v4.13.0")
	for _, name := range []string{"VERSION", "APP_VERSION", "GOGEAR_VERSION", "GOGEAR_APP_VERSION", "RELEASE_TAG", "GITHUB_REF_NAME"} {
		t.Setenv(name, "v99.0.0-launch")
	}
	if got := getHealth(t)["version"]; got != "v4.13.0" {
		t.Fatalf("version = %v, want the embedded v4.13.0 despite launch settings", got)
	}
}

// BR-039 AC-3: only "version" is added; the other fields keep their meaning
// and format.
func TestHealth_ExistingFieldsUnchanged(t *testing.T) {
	useBuildVersion(t, "v4.13.0")
	body := getHealth(t)

	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := []string{"documentation", "name", "status", "updated", "version"}
	if len(keys) != len(want) {
		t.Fatalf("fields = %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("fields = %v, want %v", keys, want)
		}
	}
	if body["status"] != "ok" || body["name"] != "GoGear-api" || body["documentation"] != "https://github.com/Sea-Shell/gogear-api" {
		t.Errorf("status, name or documentation changed: %v", body)
	}
	if s, _ := body["updated"].(string); len(s) != len("02.01.2006 15:04:05") {
		t.Errorf("updated = %q, want the DD.MM.YYYY HH:MM:SS format", s)
	}
}

// BR-039 AC-3: Swagger's info.version stays the API contract version whatever
// release is built, and the documented /health schema names the new field.
func TestHealth_SwaggerContractVersionIsNotTheReleaseTag(t *testing.T) {
	useBuildVersion(t, "v4.13.0")
	r, _, _ := wiredRouter(t)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/swagger/doc.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /swagger/doc.json = %d: %s", w.Code, w.Body)
	}
	var doc struct {
		Info        struct{ Version string }
		Definitions map[string]struct {
			Properties map[string]struct{ Type string }
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatalf("swagger doc is not JSON: %v", err)
	}
	if doc.Info.Version != "1.0" {
		t.Errorf("swagger info.version = %q, want the contract version 1.0", doc.Info.Version)
	}
	if got := doc.Definitions["models.Health"].Properties["version"].Type; got != "string" {
		t.Errorf("models.Health.version type = %q, want string; regenerate Swagger (swag init)", got)
	}
}
