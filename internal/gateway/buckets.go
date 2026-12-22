package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/versity/versitygw/auth"
	"github.com/versity/versitygw/backend"
	"github.com/versity/versitygw/s3err"
	"github.com/versity/versitygw/s3response"

	"github.com/davidallada/open-s3-for-q/internal/registry"
)

// readActions and writeActions are what a key may do in a bucket at each level: the read
// statement names every key that reaches the bucket, the write one only those with ReadWrite.
// Nothing with the bucket itself: "s3:*" would let a user rewrite the policy or delete the
// bucket. ListBucket is a read: HeadBucket, and ListBuckets showing the bucket, need it.
var (
	readActions = []string{
		"s3:GetObject", "s3:GetObjectAttributes", "s3:GetObjectTagging",
		"s3:ListBucket", "s3:GetBucketLocation",
	}
	writeActions = []string{
		"s3:PutObject", "s3:PutObjectTagging",
		"s3:DeleteObject", "s3:DeleteObjectTagging",
		"s3:AbortMultipartUpload", "s3:ListMultipartUploadParts", "s3:ListBucketMultipartUploads",
	}
)

// setAccess makes a bucket's stored owner and policy the wanted ones, and returns the access keys
// the policy names. It writes only a value that reads differently, or not at all: a folder that
// takes no write keeps being served as long as what it holds is right. The gateway only knows owners and bucket policies; spaces
// and access lists are ours.
//
// The owner is the administrator's access key. A registered folder has no
// owner record, and the backend never lists such a bucket to a user, whatever
// its policy says. The policy comes from the space's access list and the keys'
// access: its principals are the access keys of the users on the list with a
// level in the bucket. It returns those keys.
func setAccess(ctx context.Context, be backend.Backend, s registry.State, b registry.Bucket, adminAccessKey string) ([]string, error) {
	// Marshal cannot fail here or below: the values are strings and lists of strings.
	owner, _ := json.Marshal(auth.ACL{Owner: adminAccessKey})
	if stored, err := be.GetBucketAcl(ctx, &s3.GetBucketAclInput{Bucket: &b.Name}); err != nil || !bytes.Equal(stored, owner) {
		if err := be.PutBucketAcl(ctx, b.Name, owner); err != nil {
			return nil, fmt.Errorf("cannot set its owner: %w", err)
		}
	}
	var readers, writers []string
	for _, k := range s.Keys {
		switch s.Level(k, b) {
		case registry.ReadWrite:
			writers = append(writers, k.AccessKey)
			fallthrough
		case registry.ReadOnly:
			readers = append(readers, k.AccessKey)
		}
	}
	if want := policy(b.Name, readers, writers); !hasPolicy(ctx, be, b.Name, want) {
		if err := be.PutBucketPolicy(ctx, b.Name, want); err != nil {
			return nil, fmt.Errorf("cannot set its access policy: %w", err)
		}
	}
	return readers, nil
}

// hasPolicy reports whether the bucket's stored policy is want, byte for byte; nil is no policy.
// One that cannot be read is not want.
func hasPolicy(ctx context.Context, be backend.Backend, bucket string, want []byte) bool {
	stored, err := be.GetBucketPolicy(ctx, bucket)
	if want == nil {
		e, ok := errors.AsType[s3err.S3Error](err)
		return ok && e.BaseError().Code == s3err.GetAPIError(s3err.ErrNoSuchBucketPolicy).BaseError().Code
	}
	return err == nil && bytes.Equal(stored, want)
}

// policy is a bucket's policy for these keys; nil, which removes the policy, when there are
// none: nobody but the administrator has access.
func policy(bucket string, readers, writers []string) []byte {
	var statements []map[string]any
	for _, st := range []struct{ keys, actions []string }{{readers, readActions}, {writers, writeActions}} {
		if len(st.keys) > 0 {
			statements = append(statements, map[string]any{
				"Effect":    "Allow",
				"Principal": map[string]any{"AWS": st.keys},
				"Action":    st.actions,
				"Resource":  []string{"arn:aws:s3:::" + bucket, "arn:aws:s3:::" + bucket + "/*"},
			})
		}
	}
	if statements == nil {
		return nil
	}
	p, _ := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": statements})
	return p
}

// registeredBucketsOnly refuses to create or delete buckets over S3. A bucket
// is a folder in a share that an administrator registered; one made over S3
// would land in the app's state directory.
type registeredBucketsOnly struct {
	backend.Backend
	g *Gateway
}

// CreateBucket answers BucketAlreadyOwnedByYou, which clients take as success,
// for a served bucket the caller may use, and creates nothing.
func (r registeredBucketsOnly) CreateBucket(ctx context.Context, input *s3.CreateBucketInput, _ []byte) error {
	bucket := *input.Bucket
	// versitygw keeps the caller in the request's locals, keyed by string (s3api/middlewares/authentication.go:111).
	caller, ok := ctx.Value("account").(auth.Account)
	r.g.mu.Lock()
	_, open := r.g.open[bucket]
	allowed := ok && open && (caller.Access == r.g.adminKey || slices.Contains(r.g.keys[bucket], caller.Access))
	r.g.mu.Unlock()
	if allowed {
		return s3err.GetBucketErr(s3err.ErrBucketAlreadyOwnedByYou, bucket)
	}
	return s3err.GetAPIError(s3err.ErrAccessDenied)
}

func (registeredBucketsOnly) DeleteBucket(context.Context, string) error {
	return s3err.GetAPIError(s3err.ErrAccessDenied)
}

// The three calls below write an object, and are not cancelled by a stop. The stop waits for the
// requests under way, but it cancels their contexts at once, and versitygw gives up on a cancelled
// one just before it puts the finished object in place (lockObjectPublish in backend/posix/objlock.go).

func (r registeredBucketsOnly) PutObject(ctx context.Context, input s3response.PutObjectInput) (s3response.PutObjectOutput, error) {
	defer r.g.begin(write{bucket: aws.ToString(input.Bucket)})()
	return r.Backend.PutObject(context.WithoutCancel(ctx), input)
}

func (r registeredBucketsOnly) CopyObject(ctx context.Context, input s3response.CopyObjectInput) (s3response.CopyObjectOutput, error) {
	defer r.g.begin(write{bucket: aws.ToString(input.Bucket)})()
	return r.Backend.CopyObject(context.WithoutCancel(ctx), input)
}

func (r registeredBucketsOnly) CompleteMultipartUpload(ctx context.Context, input *s3.CompleteMultipartUploadInput) (s3response.CompleteMultipartUploadResult, string, error) {
	defer r.g.begin(write{bucket: aws.ToString(input.Bucket)})()
	defer r.g.begin(write{aws.ToString(input.Bucket), aws.ToString(input.UploadId)})()
	return r.Backend.CompleteMultipartUpload(context.WithoutCancel(ctx), input)
}

// These two and the three above keep files in the bucket's staging directory, which
// recoverInterrupted must leave alone meanwhile.

func (r registeredBucketsOnly) UploadPart(ctx context.Context, input *s3.UploadPartInput) (*s3.UploadPartOutput, error) {
	defer r.g.begin(write{bucket: aws.ToString(input.Bucket)})()
	return r.Backend.UploadPart(ctx, input)
}

func (r registeredBucketsOnly) UploadPartCopy(ctx context.Context, input *s3.UploadPartCopyInput) (s3response.CopyPartResult, error) {
	defer r.g.begin(write{bucket: aws.ToString(input.Bucket)})()
	return r.Backend.UploadPartCopy(ctx, input)
}
