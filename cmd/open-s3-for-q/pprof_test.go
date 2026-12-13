package main

import (
	"net/http"
	"testing"
)

// With -pprof-listen a CPU profile of the running server can be taken, which is how a slow NAS is diagnosed.
func TestPprofServesACPUProfile(t *testing.T) {
	s := newSite(t)
	gw := startGateway(t, s.stateDir, s.nas, "-pprof-listen", freePort)

	status, profile := httpGet(t, gw.listen["-pprof-listen"], "/debug/pprof/profile?seconds=1")

	if status != http.StatusOK || len(profile) == 0 {
		t.Fatalf("GET /debug/pprof/profile = %d with %d bytes, want 200 and a profile", status, len(profile))
	}
}
