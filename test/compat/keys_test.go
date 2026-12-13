package compat

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Keys with characters that change under URI encoding, and keys in
// directories, as every real client writes them, survive a write, a listing
// and a copy unchanged.
func TestKeysThatNeedEncoding(t *testing.T) {
	ctx := t.Context()
	keys := []string{"enc/sub/a b+c%25é.txt", "enc/x"}
	bodies := map[string][]byte{}
	for _, key := range keys {
		bodies[key] = randomBytes(t, 1000+len(key))
		putSource(t, key, bodies[key])
		assertObject(t, key, bodies[key])
		if _, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}); err != nil {
			t.Fatalf("HeadObject %q: %v", key, err)
		}
	}

	list, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String("enc/")})
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, o := range list.Contents {
		listed = append(listed, aws.ToString(o.Key))
	}
	if !slices.Equal(listed, keys) {
		t.Errorf("ListObjectsV2 under enc/ = %q, want %q", listed, keys)
	}

	for _, key := range keys {
		// The SDK sends CopySource as given. Escape it as boto3 and the Java SDK
		// do, with '+' as %2B: the server decodes the header as a query string.
		source := strings.ReplaceAll(url.PathEscape(bucket+"/"+key), "+", "%2B")
		dest := "enc-copy/" + key
		_, err := client.CopyObject(ctx, &s3.CopyObjectInput{Bucket: aws.String(bucket), Key: aws.String(dest), CopySource: aws.String(source)})
		if err != nil {
			t.Fatalf("CopyObject %q: %v", key, err)
		}
		assertObject(t, dest, bodies[key])
	}
}
