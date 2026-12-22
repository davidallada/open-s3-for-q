package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// inProgressSuffix is how versitygw names an upload directory it is assembling.
const inProgressSuffix = ".inprogress"

// staged is a multipart upload with its parts uploaded and Complete not yet called.
type staged struct {
	id      *string
	parts   []types.CompletedPart
	size    int
	keyDir  string // the key's staging directory in the bucket's folder
	claimed string // the upload directory's name while Complete assembles it
}

// complete is the request that completes the upload.
func (u staged) complete(bucket, key string) *s3.CompleteMultipartUploadInput {
	return &s3.CompleteMultipartUploadInput{
		Bucket: aws.String(bucket), Key: aws.String(key), UploadId: u.id,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: u.parts},
	}
}

// stageUpload uploads two parts of a new multipart upload into the bucket in folder.
func stageUpload(t *testing.T, client *s3.Client, folder, bucket, key string) staged {
	t.Helper()
	ctx := t.Context()
	up, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		t.Fatal(err)
	}
	u := staged{id: up.UploadId}
	claim := sha256.New()
	for i, body := range [][]byte{bytes.Repeat([]byte("a"), 5<<20), []byte("tail")} {
		n := aws.Int32(int32(i + 1))
		out, err := client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String(bucket), Key: aws.String(key), UploadId: up.UploadId, PartNumber: n, Body: bytes.NewReader(body)})
		if err != nil {
			t.Fatal(err)
		}
		u.parts = append(u.parts, types.CompletedPart{PartNumber: n, ETag: out.ETag})
		u.size += len(body)
		fmt.Fprintf(claim, "%d:%s;", *n, strings.Trim(*out.ETag, `"`))
	}
	u.keyDir = filepath.Join(folder, ".sgwtmp", "multipart", fmt.Sprintf("%x", sha256.Sum256([]byte(key))))
	// The claim name carries a SHA-256 of each part's number and ETag, then the part count (posix.go:2754-2766, v1.12.1-0.20261216214628-dc39607ff57e).
	u.claimed = filepath.Join(u.keyDir, fmt.Sprintf("%s.%x-2%s", *up.UploadId, claim.Sum(nil), inProgressSuffix))
	return u
}

// The state a kill during CompleteMultipartUpload leaves behind (the "deterministic repro" in
// https://github.com/versity/versitygw/issues/2542): after a restart, a retried Complete must
// produce the object (requirement R13).
func TestInterruptedCompleteSucceedsAfterRestart(t *testing.T) {
	s := newSite(t)
	folder := s.addBucket("bucket1")

	gw := s.start()
	up := stageUpload(t, gw.client(rootAccess, rootSecret), folder, "bucket1", "big")
	gw.stop()
	if err := os.Rename(filepath.Join(up.keyDir, *up.id), up.claimed); err != nil {
		t.Fatal(err)
	}

	client := s.start().client(rootAccess, rootSecret)
	if _, err := client.CompleteMultipartUpload(t.Context(), up.complete("bucket1", "big")); err != nil {
		t.Fatalf("retried Complete: %v", err)
	}
	if got := len(objectBody(t, client, "bucket1", "big")); got != up.size {
		t.Fatalf("object is %d bytes after the retried Complete, want %d", got, up.size)
	}
}

// A kill after the object was published but before the upload directory was
// removed leaves the in-progress directory too. Restoring it would make the
// upload live again, and a retried Complete would then write the old bytes
// over whatever the key holds by then.
func TestRecoveryDropsAnUploadThatWasPublished(t *testing.T) {
	s := newSite(t)
	folder := s.addBucket("bucket1")
	ctx := t.Context()
	bucket, key := aws.String("bucket1"), aws.String("big")

	gw := s.start()
	client := gw.client(rootAccess, rootSecret)
	up := stageUpload(t, client, folder, "bucket1", "big")
	keyDir := up.keyDir
	// Keep the key's staging directory as it is before Complete. cp -a, because the xattrs matter.
	saved := filepath.Join(t.TempDir(), "saved")
	if out, err := exec.Command("cp", "-a", keyDir, saved).CombinedOutput(); err != nil {
		t.Fatalf("cp -a: %v: %s", err, out)
	}
	complete := up.complete("bucket1", "big")
	if _, err := client.CompleteMultipartUpload(ctx, complete); err != nil {
		t.Fatal(err)
	}
	gw.stop()

	// What the kill leaves: the object, and the upload directory under its in-progress name.
	if err := os.RemoveAll(keyDir); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cp", "-a", saved, keyDir).CombinedOutput(); err != nil {
		t.Fatalf("cp -a: %v: %s", err, out)
	}
	if err := os.Rename(filepath.Join(keyDir, *up.id), up.claimed); err != nil {
		t.Fatal(err)
	}

	client = s.start().client(rootAccess, rootSecret)
	if _, err := os.Stat(filepath.Join(keyDir, *up.id)); err == nil {
		t.Error("recovery made the published upload live again")
	}
	// Another client replaces the key, and only then does the first client, which never saw
	// the answer, retry. The retry must not bring the old bytes back.
	if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: bucket, Key: key, Body: bytes.NewReader([]byte("newer"))}); err != nil {
		t.Fatal(err)
	}
	_, _ = client.CompleteMultipartUpload(ctx, complete) // NoSuchUpload; what matters is that it does not write
	if body := objectBody(t, client, *bucket, *key); string(body) != "newer" {
		t.Fatalf("the newer object was replaced by %d bytes of the old upload", len(body))
	}
}
