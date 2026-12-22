package main

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// accessSite has the space "shared", with alice on its list, holding bucket-a and bucket-b.
func accessSite(t *testing.T) *site {
	t.Helper()
	s, _ := consoleSite(t)
	share := t.TempDir()
	if err := s.reg.AddSpace(registry.Space{Name: "shared", Path: share, Users: []string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bucket-a", "bucket-b"} {
		if err := os.Mkdir(filepath.Join(share, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := s.reg.AddBucket(registry.Bucket{Name: name, Space: "shared", Dir: name}); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// accessClient starts the gateway with one key of alice with this access, and returns its S3 client.
func accessClient(t *testing.T, a registry.Access) (*site, running, *s3.Client, registry.Key) {
	t.Helper()
	s := accessSite(t)
	key, err := s.reg.CreateKey("alice", "", a)
	if err != nil {
		t.Fatal(err)
	}
	gw := s.start()
	return s, gw, gw.client(key.AccessKey, key.SecretKey), key
}

func listed(t *testing.T, client *s3.Client) []string {
	t.Helper()
	out, err := client.ListBuckets(t.Context(), &s3.ListBucketsInput{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range out.Buckets {
		names = append(names, aws.ToString(b.Name))
	}
	return names
}

// seed writes an object as the administrator.
func seed(t *testing.T, gw running, bucket, key string) {
	t.Helper()
	if err := put(t, gw.client(rootAccess, rootSecret), bucket, key); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, client *s3.Client, bucket, key string) error {
	t.Helper()
	out, err := client.GetObject(t.Context(), &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return err
	}
	return out.Body.Close()
}

func del(t *testing.T, client *s3.Client, bucket, key string) error {
	t.Helper()
	_, err := client.DeleteObject(t.Context(), &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	return err
}

var (
	readOnlyEverywhere = registry.Access{Every: registry.ReadOnly}
	readAWriteB        = registry.Access{Buckets: map[string]registry.Level{"bucket-a": registry.ReadOnly, "bucket-b": registry.ReadWrite}}
	onlyAReadWrite     = registry.Access{Buckets: map[string]registry.Level{"bucket-a": registry.ReadWrite}}
)

func TestFullAccessKeyWritesEveryBucketOfItsSpace(t *testing.T) {
	_, _, alice, _ := accessClient(t, registry.FullAccess)
	if err := put(t, alice, "bucket-a", "x"); err != nil {
		t.Errorf("put to bucket-a: %v", err)
	}
	if err := put(t, alice, "bucket-b", "x"); err != nil {
		t.Errorf("put to bucket-b: %v", err)
	}
}

func TestReadOnlyKeyReads(t *testing.T) {
	_, gw, alice, _ := accessClient(t, readOnlyEverywhere)
	seed(t, gw, "bucket-a", "obj")
	if err := get(t, alice, "bucket-a", "obj"); err != nil {
		t.Errorf("get: %v", err)
	}
}

func TestReadOnlyKeyListsObjects(t *testing.T) {
	_, _, alice, _ := accessClient(t, readOnlyEverywhere)
	if _, err := alice.ListObjectsV2(t.Context(), &s3.ListObjectsV2Input{Bucket: aws.String("bucket-a")}); err != nil {
		t.Errorf("ListObjectsV2: %v", err)
	}
}

// minio-go clients call HeadBucket each time they start.
func TestReadOnlyKeyPassesHeadBucket(t *testing.T) {
	_, _, alice, _ := accessClient(t, readOnlyEverywhere)
	if _, err := alice.HeadBucket(t.Context(), &s3.HeadBucketInput{Bucket: aws.String("bucket-a")}); err != nil {
		t.Errorf("HeadBucket: %v", err)
	}
}

func TestReadOnlyKeySeesItsBucketsInListBuckets(t *testing.T) {
	_, _, alice, _ := accessClient(t, readOnlyEverywhere)
	if got := listed(t, alice); !slices.Equal(got, []string{"bucket-a", "bucket-b"}) {
		t.Errorf("ListBuckets = %v, want both buckets", got)
	}
}

func TestReadOnlyKeyCannotWrite(t *testing.T) {
	_, _, alice, _ := accessClient(t, readOnlyEverywhere)
	wantCode(t, put(t, alice, "bucket-a", "x"), "AccessDenied")
}

func TestReadOnlyKeyCannotDelete(t *testing.T) {
	_, gw, alice, _ := accessClient(t, readOnlyEverywhere)
	seed(t, gw, "bucket-a", "obj")
	wantCode(t, del(t, alice, "bucket-a", "obj"), "AccessDenied")
}

func TestReadOnlyKeyCannotStartAMultipartUpload(t *testing.T) {
	_, _, alice, _ := accessClient(t, readOnlyEverywhere)
	_, err := alice.CreateMultipartUpload(t.Context(), &s3.CreateMultipartUploadInput{Bucket: aws.String("bucket-a"), Key: aws.String("x")})
	wantCode(t, err, "AccessDenied")
}

// A copy needs read on its source: a key read only in bucket-a and read and write in bucket-b copies from a to b.
func TestCopyFromAReadOnlyBucketIntoAReadWriteOne(t *testing.T) {
	_, gw, alice, _ := accessClient(t, readAWriteB)
	seed(t, gw, "bucket-a", "src")
	_, err := alice.CopyObject(t.Context(), &s3.CopyObjectInput{Bucket: aws.String("bucket-b"), Key: aws.String("dst"), CopySource: aws.String("bucket-a/src")})
	if err != nil {
		t.Errorf("CopyObject from bucket-a to bucket-b: %v", err)
	}
}

func TestEachBucketKeepsItsOwnLevel(t *testing.T) {
	_, _, alice, _ := accessClient(t, readAWriteB)
	wantCode(t, put(t, alice, "bucket-a", "x"), "AccessDenied")
	if err := put(t, alice, "bucket-b", "x"); err != nil {
		t.Errorf("put to bucket-b: %v", err)
	}
}

func TestKeyCannotReadABucketItDoesNotName(t *testing.T) {
	_, gw, alice, _ := accessClient(t, onlyAReadWrite)
	seed(t, gw, "bucket-b", "secret")
	wantCode(t, get(t, alice, "bucket-b", "secret"), "AccessDenied")
}

func TestKeyCannotListABucketItDoesNotName(t *testing.T) {
	_, _, alice, _ := accessClient(t, onlyAReadWrite)
	_, err := alice.ListObjectsV2(t.Context(), &s3.ListObjectsV2Input{Bucket: aws.String("bucket-b")})
	wantCode(t, err, "AccessDenied")
}

func TestKeyListsOnlyTheBucketsItNames(t *testing.T) {
	_, _, alice, _ := accessClient(t, onlyAReadWrite)
	if got := listed(t, alice); !slices.Equal(got, []string{"bucket-a"}) {
		t.Errorf("ListBuckets = %v, want [bucket-a]", got)
	}
}

func TestCreateBucketOfABucketTheKeyDoesNotNameIsRefused(t *testing.T) {
	s, _, alice, _ := accessClient(t, onlyAReadWrite)
	wantCode(t, createBucket(t, s, alice, "bucket-b"), "AccessDenied")
}

// Clients that make sure their bucket exists at start work with a read only key too.
func TestCreateBucketOfAReadOnlyBucketAnswersOwnedByYou(t *testing.T) {
	s, _, alice, _ := accessClient(t, readOnlyEverywhere)
	wantOwnedByYou(t, createBucket(t, s, alice, "bucket-a"))
}

func TestKeyWithNoAccessIsRefusedEverywhere(t *testing.T) {
	_, _, alice, _ := accessClient(t, registry.Access{})
	wantCode(t, put(t, alice, "bucket-a", "x"), "AccessDenied")
	if got := listed(t, alice); len(got) != 0 {
		t.Errorf("ListBuckets = %v, want none", got)
	}
}

// The API changes a key's access, and the running gateway follows at once.
func TestAPIChangesAKeysAccessAtOnce(t *testing.T) {
	_, gw, alice, key := accessClient(t, onlyAReadWrite)
	gw.adminClient(t).must("PUT", "/api/v1/keys/"+key.AccessKey+"/access", registry.Access{Buckets: map[string]registry.Level{"bucket-a": registry.ReadOnly}}, nil)
	wantCode(t, put(t, alice, "bucket-a", "x"), "AccessDenied")
}

func TestAPICreatesAKeyWithFullAccessByDefault(t *testing.T) {
	gw := accessSite(t).start()
	var key registry.Key
	gw.adminClient(t).must("POST", "/api/v1/keys", map[string]any{"user": "alice"}, &key)
	if !reflect.DeepEqual(key.Access, registry.FullAccess) {
		t.Errorf("access = %+v, want full access", key.Access)
	}
}

func TestAPICreatesAKeyWithTheAccessGiven(t *testing.T) {
	gw := accessSite(t).start()
	var key registry.Key
	gw.adminClient(t).must("POST", "/api/v1/keys", map[string]any{"user": "alice", "access": readAWriteB}, &key)
	if !reflect.DeepEqual(key.Access, readAWriteB) {
		t.Errorf("access = %+v, want %+v", key.Access, readAWriteB)
	}
	wantCode(t, put(t, gw.client(key.AccessKey, key.SecretKey), "bucket-a", "x"), "AccessDenied")
}

func TestAPIRefusesAccessOutsideTheUsersSpaces(t *testing.T) {
	gw := accessSite(t).start()
	if status := gw.adminClient(t).do("POST", "/api/v1/keys", map[string]any{"user": "bob", "access": onlyAReadWrite}, nil); status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", status)
	}
}

func TestConsoleCreatesAKeyWithALevelPerBucket(t *testing.T) {
	browser := accessSite(t).start().adminClient(t)
	browser.submit("/keys", url.Values{"key": {"alice"}, "reach": {"some"}, "b.bucket-a": {"read"}, "b.bucket-b": {""}})
	keys := browser.state().Keys
	want := registry.Access{Buckets: map[string]registry.Level{"bucket-a": registry.ReadOnly}}
	if len(keys) != 1 || !reflect.DeepEqual(keys[0].Access, want) {
		t.Errorf("keys after Create key read only in bucket-a = %+v", keys)
	}
}

func TestConsoleCreatesAKeyReadOnlyEverywhere(t *testing.T) {
	browser := accessSite(t).start().adminClient(t)
	browser.submit("/keys", url.Values{"key": {"alice"}, "reach": {"all"}, "every": {"read"}})
	if keys := browser.state().Keys; len(keys) != 1 || !reflect.DeepEqual(keys[0].Access, readOnlyEverywhere) {
		t.Errorf("keys after Create key read only everywhere = %+v", keys)
	}
}

func TestConsoleCreateKeyWithOnlyTheseAndNoLevelIsRefused(t *testing.T) {
	browser := accessSite(t).start().adminClient(t)
	status, body, _ := browser.submit("/keys", url.Values{"key": {"alice"}, "reach": {"some"}, "b.bucket-a": {""}})
	if status != http.StatusBadRequest || !strings.Contains(body, "or pick No bucket.") || len(browser.state().Keys) != 0 {
		t.Errorf("Only these buckets with no level = %d, %d keys; want 400 with the refusal, no key", status, len(browser.state().Keys))
	}
}

func TestConsoleKeyRowSaysWhatTheKeyMayDo(t *testing.T) {
	_, gw, _, _ := accessClient(t, readAWriteB)
	gw.adminClient(t).page("/users?user=alice", "Access: read and write in bucket-b; read only in bucket-a")
}

func TestConsoleAccessPanelShowsEachBucketsLevel(t *testing.T) {
	_, gw, _, key := accessClient(t, readAWriteB)
	gw.adminClient(t).page("/users?user=alice&access="+key.AccessKey+"&still=1", panelTitle("Access of the key "+key.AccessKey),
		`value="some" checked`, `name="b.bucket-a"><option value="">No access</option><option value="readwrite">Read and write</option><option value="read" selected>`)
}

// Saved from the Access panel, the change is in effect, and the user's panel comes back with the toast.
func TestConsoleAccessPanelSavesNoBucket(t *testing.T) {
	_, gw, alice, key := accessClient(t, onlyAReadWrite)
	page := gw.adminClient(t).done("/keys/access", url.Values{"access": {key.AccessKey}, "reach": {"none"}})
	if !strings.Contains(page, panelTitle("alice")) || !strings.Contains(page, "Access: no bucket") {
		t.Errorf("after saving No bucket the user's panel is not back with the key reaching no bucket:\n%s", page)
	}
	wantCode(t, put(t, alice, "bucket-a", "x"), "AccessDenied")
}

func TestConsoleBucketPanelCountsOnlyKeysThatReachIt(t *testing.T) {
	_, gw, _, _ := accessClient(t, onlyAReadWrite)
	gw.adminClient(t).page("/buckets?edit=bucket-b", "0 keys reach it")
}

func TestActivityRecordsAKeysAccessChange(t *testing.T) {
	_, gw, _, key := accessClient(t, onlyAReadWrite)
	browser := gw.adminClient(t)
	browser.must("PUT", "/api/v1/keys/"+key.AccessKey+"/access", readOnlyEverywhere, nil)
	browser.page("/activity", "Access of the key "+key.AccessKey[:4]+"… of alice changed from read and write in bucket-a to read only in every bucket of its spaces.")
}
