package gateway

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// AbortAbandoned aborts, in every served bucket, each multipart upload that no
// part has reached for maxAge, and returns how many it aborted (requirement S2).
//
// The posix backend reports as an upload's Initiated time its directory's
// modification time, which every part that lands in it moves on. So the age is
// the time since the last part, and an upload that is still being written is
// not old. A part that lands between the listing and the abort makes the abort
// fail its IfMatchInitiatedTime check, and the upload is kept.
func (g *Gateway) AbortAbandoned(ctx context.Context, maxAge time.Duration) int {
	g.mu.Lock()
	buckets := slices.Sorted(maps.Keys(g.open))
	g.mu.Unlock()
	aborted := 0
	for _, bucket := range buckets {
		in := &s3.ListMultipartUploadsInput{Bucket: aws.String(bucket), MaxUploads: aws.Int32(1000)}
		for ctx.Err() == nil {
			page, err := g.be.ListMultipartUploads(ctx, in)
			if err != nil {
				slog.Warn("abandoned uploads: cannot list the uploads of a bucket", slog.String("bucket", bucket), slog.Any("err", err))
				break
			}
			for _, u := range page.Uploads {
				age := time.Since(u.Initiated)
				if age < maxAge || ctx.Err() != nil {
					continue
				}
				err := g.be.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
					Bucket: aws.String(bucket), Key: aws.String(u.Key), UploadId: aws.String(u.UploadID),
					IfMatchInitiatedTime: aws.Time(u.Initiated),
				})
				if err != nil {
					slog.Warn("abandoned uploads: cannot abort an upload", slog.String("bucket", bucket), slog.String("key", u.Key), slog.String("upload_id", u.UploadID), slog.Any("err", err))
					continue
				}
				aborted++
				slog.Info("abandoned uploads: aborted an upload", slog.String("bucket", bucket), slog.String("key", u.Key), slog.String("upload_id", u.UploadID), slog.Duration("age", age.Round(time.Second)))
			}
			if !page.IsTruncated {
				break
			}
			in.KeyMarker, in.UploadIdMarker = aws.String(page.NextKeyMarker), aws.String(page.NextUploadIDMarker)
		}
	}
	return aborted
}
