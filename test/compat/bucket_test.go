package compat

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// A client that makes sure its bucket exists at start-up takes this answer as success.
func TestCreateBucketOfTheRegisteredBucketAnswersOwnedByYou(t *testing.T) {
	_, err := client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String(bucket)})
	wantAPIError(t, err, "BucketAlreadyOwnedByYou")
}

// The answer creates nothing either way: only the console registers buckets.
func TestCreateBucketOfAnUnregisteredNameIsRefused(t *testing.T) {
	_, err := client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: aws.String("compat-not-registered")})
	wantAPIError(t, err, "AccessDenied")
}
