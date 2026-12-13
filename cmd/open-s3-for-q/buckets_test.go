package main

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// R7, R8, R10: two buckets in two shares behind one endpoint. A user reaches
// the buckets of the space it is listed on and no other, and each bucket's
// files and multipart staging stay in its own folder.
func TestAccessFollowsTheSpaceAccessList(t *testing.T) {
	s := newSite(t)
	folderA := s.addBucket("bucket-a", "alice")
	folderB := s.addBucket("bucket-b", "bob")
	aliceKey := s.addUser(localUser("alice"))
	bobKey := s.addUser(localUser("bob"))
	gw := s.start()
	alice, bob := gw.client(aliceKey.AccessKey, aliceKey.SecretKey), gw.client(bobKey.AccessKey, bobKey.SecretKey)
	ctx := t.Context()

	if err := put(t, alice, "bucket-a", "from-alice"); err != nil {
		t.Fatalf("alice writes to her space's bucket: %v", err)
	}
	if _, err := alice.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("bucket-a"), Key: aws.String("from-alice")}); err != nil {
		t.Fatalf("alice reads from her space's bucket: %v", err)
	}
	if err := put(t, bob, "bucket-b", "from-bob"); err != nil {
		t.Fatalf("bob writes to his space's bucket: %v", err)
	}
	for _, path := range []string{filepath.Join(folderA, "from-alice"), filepath.Join(folderB, "from-bob")} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("object is not in its bucket's folder: %v", err)
		}
	}

	wantCode(t, put(t, alice, "bucket-b", "intruder"), "AccessDenied")
	_, err := alice.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("bucket-b"), Key: aws.String("from-bob")})
	wantCode(t, err, "AccessDenied")
	_, err = alice.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("bucket-b")})
	wantCode(t, err, "AccessDenied")

	if got := listed(t, alice); !slices.Equal(got, []string{"bucket-a"}) {
		t.Errorf("alice lists %v, want only [bucket-a]", got)
	}

	// Multipart staging sits inside the bucket's own folder, so it is on the bucket's dataset.
	up, err := alice.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("bucket-a"), Key: aws.String("staged")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = alice.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("bucket-a"), Key: aws.String("staged"), UploadId: up.UploadId, PartNumber: aws.Int32(1), Body: bytes.NewReader([]byte("part"))})
	if err != nil {
		t.Fatal(err)
	}
	staged, err := filepath.Glob(filepath.Join(folderA, ".sgwtmp", "multipart", "*", *up.UploadId, "1"))
	if err != nil || len(staged) != 1 {
		t.Errorf("the staged part is not under %s/.sgwtmp: found %v, %v", folderA, staged, err)
	}
}

// ACLs give no access, so only the generated bucket policies decide who reaches a bucket:
// not even the administrator can grant a key a bucket outside its spaces with an ACL.
func TestACLsGiveNoAccess(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket-a", "alice")
	s.addBucket("bucket-b", "bob")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	root, alice := gw.client(rootAccess, rootSecret), gw.client(key.AccessKey, key.SecretKey)
	ctx := t.Context()

	_, err := root.PutBucketAcl(ctx, &s3.PutBucketAclInput{Bucket: aws.String("bucket-b"), GrantRead: aws.String(key.AccessKey)})
	wantCode(t, err, "AccessControlListNotSupported")
	_, err = alice.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("bucket-b")})
	wantCode(t, err, "AccessDenied")
}

// The bucket itself is the administrator's: users cannot change its policy,
// and nobody creates or deletes buckets over S3.
func TestBucketAdministrationIsRefused(t *testing.T) {
	s := newSite(t)
	s.addBucket("bucket-a", "alice")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	root, alice := gw.client(rootAccess, rootSecret), gw.client(key.AccessKey, key.SecretKey)
	ctx := t.Context()

	for name, client := range map[string]*s3.Client{"administrator": root, "alice": alice} {
		_, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("made-over-s3")})
		if err == nil {
			t.Errorf("%s created a bucket over S3", name)
		}
		_, err = client.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String("bucket-a")})
		if err == nil {
			t.Errorf("%s deleted a bucket over S3", name)
		}
	}
	_, err := alice.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: aws.String("bucket-a"),
		Policy: aws.String(`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"s3:*","Resource":"arn:aws:s3:::bucket-a/*"}]}`)})
	wantCode(t, err, "AccessDenied")
	_, err = alice.DeleteBucketPolicy(ctx, &s3.DeleteBucketPolicyInput{Bucket: aws.String("bucket-a")})
	wantCode(t, err, "AccessDenied")

	if err := put(t, alice, "bucket-a", "still-works"); err != nil {
		t.Errorf("alice lost access after the refused calls: %v", err)
	}
}

// createBucket calls CreateBucket and fails the test if the name then exists
// in the state directory or among the gateway's bucket links: whatever the
// answer, nothing is made.
func createBucket(t *testing.T, s *site, client *s3.Client, name string) error {
	t.Helper()
	_, err := client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(name)})
	for _, path := range []string{filepath.Join(s.stateDir, name), filepath.Join(s.stateDir, "buckets", name)} {
		if info, lerr := os.Lstat(path); lerr == nil && info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("CreateBucket %s made %s", name, path)
		}
	}
	return err
}

// wantOwnedByYou checks for the answer clients take as "the bucket exists".
func wantOwnedByYou(t *testing.T, err error) {
	t.Helper()
	wantCode(t, err, "BucketAlreadyOwnedByYou")
	if re := (*smithyhttp.ResponseError)(nil); !errors.As(err, &re) || re.HTTPStatusCode() != http.StatusConflict {
		t.Errorf("err = %v, want HTTP 409", err)
	}
}

// aliceSite starts a gateway with bucket-a, open to alice, and bucket-b, open to
// bob, and returns alice's client.
func aliceSite(t *testing.T) (*site, running, *s3.Client) {
	t.Helper()
	s := newSite(t)
	s.addBucket("bucket-a", "alice")
	s.addBucket("bucket-b", "bob")
	key := s.addUser(localUser("alice"))
	gw := s.start()
	return s, gw, gw.client(key.AccessKey, key.SecretKey)
}

// A client that makes sure its bucket exists at start-up calls CreateBucket
// and takes BucketAlreadyOwnedByYou as success.
func TestCreateBucketOfAUsableBucketAnswersOwnedByYou(t *testing.T) {
	s, _, alice := aliceSite(t)
	wantOwnedByYou(t, createBucket(t, s, alice, "bucket-a"))
}

func TestCreateBucketOfARegisteredBucketAnswersOwnedByYouToTheAdministrator(t *testing.T) {
	s, gw, _ := aliceSite(t)
	wantOwnedByYou(t, createBucket(t, s, gw.client(rootAccess, rootSecret), "bucket-a"))
}

func TestCreateBucketOfAnotherSpacesBucketIsRefused(t *testing.T) {
	s, _, alice := aliceSite(t)
	wantCode(t, createBucket(t, s, alice, "bucket-b"), "AccessDenied")
}

func TestCreateBucketOfAnUnregisteredNameIsRefused(t *testing.T) {
	s, gw, _ := aliceSite(t)
	wantCode(t, createBucket(t, s, gw.client(rootAccess, rootSecret), "made-over-s3"), "AccessDenied")
}

// Taken off the space's list, alice loses the answer with the access.
func TestCreateBucketAnswerFollowsTheAccessList(t *testing.T) {
	s, gw, alice := aliceSite(t)
	wantOwnedByYou(t, createBucket(t, s, alice, "bucket-a"))
	gw.adminClient(t).must("PUT", "/api/v1/spaces/bucket-a-space/users", map[string][]string{"users": {}}, nil)
	wantCode(t, createBucket(t, s, alice, "bucket-a"), "AccessDenied")
}

// Users' keys have versitygw's role "userplus", which lets a CreateBucket reach
// the backend, so only our backend refuses it. This must stay green across a
// versitygw version bump.
func TestUserCannotCreateABucket(t *testing.T) {
	s, _, alice := aliceSite(t)
	wantCode(t, createBucket(t, s, alice, "made-by-alice"), "AccessDenied")
}

// A bucket that is a whole share holds the NAS's own directories. They are
// not objects: not listed, not readable, not writable, and left on disk.
func TestNASDirectoriesAreNotObjects(t *testing.T) {
	s := newSite(t)
	s.nas.Reserved = []string{"@Recycle", "@Recently-Snapshot"}
	folder := s.addBucket("whole-share")
	for _, path := range []string{"@Recycle/deleted.txt", "@Recently-Snapshot/snap/file", "kept.txt"} {
		full := filepath.Join(folder, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	root := s.start().client(rootAccess, rootSecret)
	ctx := t.Context()

	list, err := root.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("whole-share")})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Contents) != 1 || aws.ToString(list.Contents[0].Key) != "kept.txt" {
		var keys []string
		for _, o := range list.Contents {
			keys = append(keys, aws.ToString(o.Key))
		}
		t.Errorf("listing = %v, want only kept.txt", keys)
	}
	if _, err := root.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("whole-share"), Key: aws.String("@Recycle/deleted.txt")}); err == nil {
		t.Error("a file in the recycle bin was readable over S3")
	}
	if err := put(t, root, "whole-share", "@Recycle/planted"); err == nil {
		t.Error("an object was written into the recycle bin over S3")
	}
	if _, err := root.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("whole-share"), Key: aws.String("@Recycle/deleted.txt")}); err == nil {
		t.Error("DeleteObject in the recycle bin did not fail")
	}
	if _, err := os.Stat(filepath.Join(folder, "@Recycle", "deleted.txt")); err != nil {
		t.Errorf("the recycle bin's file is gone: %v", err)
	}
}
