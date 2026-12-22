package gateway

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/versity/versitygw/s3response"

	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// One sweep aborts the uploads of every page of the listing.
func TestAbortAbandonedReadsEveryPage(t *testing.T) {
	old := uploadsPerPage
	t.Cleanup(func() { uploadsPerPage = old })
	uploadsPerPage = 2
	share := t.TempDir()
	if err := os.Mkdir(filepath.Join(share, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	g, err := Open(t.TempDir(), "admin", nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Apply(t.Context(), func() registry.State {
		return registry.State{
			Spaces:  []registry.Space{{Name: "ssd", Path: share}},
			Buckets: []registry.Bucket{{Name: "b", Space: "ssd", Dir: "b"}},
		}
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if _, err := g.be.CreateMultipartUpload(t.Context(), s3response.CreateMultipartUploadInput{
			Bucket: aws.String("b"), Key: aws.String(fmt.Sprintf("key%d", i)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if n := g.AbortAbandoned(t.Context(), 0); n != 5 {
		t.Errorf("one sweep aborted %d uploads, want all 5", n)
	}
}
