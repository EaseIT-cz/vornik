// Package s3test is the in-memory stand-in for an S3 server that tests put
// behind the S3 backend (s3.NewWithClient), so a test of retention, erasure or
// staging runs the real backend code without a server.
package s3test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Client is an in-memory S3 client for tests.
// Captures inputs from every method so assertions can verify the
// Backend translated the FileBackend call into the right SDK request.
type Client struct {
	Objects map[string][]byte

	PutErr    error
	GetErr    error
	DeleteErr error
	HeadErr   error
	ListErr   error
	// PageSize caps each List page (0 = unlimited).
	PageSize  int
	ListCalls int
	// OmitToken makes a truncated page carry no NextContinuationToken,
	// as some S3-compatible servers do (GitHub #443); StartAfter is honoured.
	OmitToken bool

	// Last call recorders.
	LastPut    *awss3.PutObjectInput
	LastGet    *awss3.GetObjectInput
	LastDelete *awss3.DeleteObjectInput
	LastHead   *awss3.HeadObjectInput
	LastList   *awss3.ListObjectsV2Input
}

// NewClient returns an empty in-memory bucket.
func NewClient() *Client { return &Client{Objects: map[string][]byte{}} }

// PutObject stores the body, or answers PutErr.
func (c *Client) PutObject(_ context.Context, in *awss3.PutObjectInput, _ ...func(*awss3.Options)) (*awss3.PutObjectOutput, error) {
	c.LastPut = in
	if c.PutErr != nil {
		return nil, c.PutErr
	}
	body, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	c.Objects[aws.ToString(in.Key)] = body
	return &awss3.PutObjectOutput{}, nil
}

// GetObject returns the body, or answers GetErr.
func (c *Client) GetObject(_ context.Context, in *awss3.GetObjectInput, _ ...func(*awss3.Options)) (*awss3.GetObjectOutput, error) {
	c.LastGet = in
	if c.GetErr != nil {
		return nil, c.GetErr
	}
	body, ok := c.Objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	return &awss3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(body))}, nil
}

// DeleteObject removes the object, or answers DeleteErr.
func (c *Client) DeleteObject(_ context.Context, in *awss3.DeleteObjectInput, _ ...func(*awss3.Options)) (*awss3.DeleteObjectOutput, error) {
	c.LastDelete = in
	if c.DeleteErr != nil {
		return nil, c.DeleteErr
	}
	delete(c.Objects, aws.ToString(in.Key))
	return &awss3.DeleteObjectOutput{}, nil
}

// HeadObject describes the object, or answers HeadErr.
func (c *Client) HeadObject(_ context.Context, in *awss3.HeadObjectInput, _ ...func(*awss3.Options)) (*awss3.HeadObjectOutput, error) {
	c.LastHead = in
	if c.HeadErr != nil {
		return nil, c.HeadErr
	}
	body, ok := c.Objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NotFound{}
	}
	sz := int64(len(body))
	tag := `"abc"`
	return &awss3.HeadObjectOutput{ContentLength: &sz, ETag: &tag}, nil
}

// ListObjectsV2 returns one page of PageSize objects, or answers ListErr.
func (c *Client) ListObjectsV2(_ context.Context, in *awss3.ListObjectsV2Input, _ ...func(*awss3.Options)) (*awss3.ListObjectsV2Output, error) {
	c.LastList = in
	c.ListCalls++
	if c.ListErr != nil {
		return nil, c.ListErr
	}
	// Gather matching keys + sort for deterministic pagination.
	prefix := aws.ToString(in.Prefix)
	matched := make([]string, 0, len(c.Objects))
	for k := range c.Objects {
		if prefix == "" || strings.HasPrefix(k, prefix) {
			matched = append(matched, k)
		}
	}
	// Deterministic order.
	sort.Strings(matched)

	// Continuation token = the next index to read, encoded as a
	// hex string so the test can assert it without typing magic
	// numbers.
	start := 0
	if in.ContinuationToken != nil {
		var n int
		_, _ = fmt.Sscanf(*in.ContinuationToken, "%d", &n)
		start = n
	}
	if sa := aws.ToString(in.StartAfter); sa != "" {
		for start < len(matched) && matched[start] <= sa {
			start++
		}
	}
	end := len(matched)
	if c.PageSize > 0 && start+c.PageSize < end {
		end = start + c.PageSize
	}

	contents := make([]s3types.Object, 0, end-start)
	for _, k := range matched[start:end] {
		body := c.Objects[k]
		sz := int64(len(body))
		etag := `"abc"`
		key := k
		contents = append(contents, s3types.Object{Key: &key, Size: &sz, ETag: &etag})
	}
	truncated := end < len(matched)
	out := &awss3.ListObjectsV2Output{
		Contents:    contents,
		IsTruncated: &truncated,
	}
	if truncated && !c.OmitToken {
		tok := fmt.Sprintf("%d", end)
		out.NextContinuationToken = &tok
	}
	return out, nil
}
