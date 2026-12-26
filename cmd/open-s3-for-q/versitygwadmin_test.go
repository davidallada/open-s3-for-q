package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
)

// versitygw's own admin API answers the root key; neither S3 port, the plain-HTTP one least of
// all, may serve it.
func TestS3PortsDoNotServeVersitygwAdminAPI(t *testing.T) {
	https, plain := startTLSGateway(t, newSite(t))
	for name, g := range map[string]running{"HTTPS": https, "plain HTTP": plain} {
		t.Run(name, func(t *testing.T) {
			if status := adminListBucketsAsRoot(t, g); status == http.StatusOK {
				t.Errorf("%s port answered versitygw's admin PATCH /list-buckets with 200; want no admin API", name)
			}
		})
	}
}

// adminListBucketsAsRoot sends versitygw's admin request PATCH /list-buckets signed with the root
// key and returns the status.
func adminListBucketsAsRoot(t *testing.T, g running) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "PATCH", g.endpoint()+"/list-buckets", nil)
	if err != nil {
		t.Fatal(err)
	}
	empty := sha256.Sum256(nil)
	hash := hex.EncodeToString(empty[:])
	req.Header.Set("X-Amz-Content-Sha256", hash)
	creds := aws.Credentials{AccessKeyID: rootAccess, SecretAccessKey: rootSecret}
	if err := v4.NewSigner().SignHTTP(t.Context(), creds, req, hash, "s3", region, time.Now()); err != nil {
		t.Fatal(err)
	}
	resp, err := g.httpClient().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}
