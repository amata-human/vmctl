// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackregistry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

func (c Client) blobRangeSize() int64 {
	if c.rangeSize > 0 {
		return c.rangeSize
	}
	return 256 << 20
}

func blobURL(blob name.Digest) url.URL {
	return url.URL{Scheme: blob.Scheme(), Host: blob.RegistryStr(), Path: "/v2/" + blob.RepositoryStr() + "/blobs/" + blob.Identifier()}
}

func blobGETRejected(err error, blob name.Digest) bool {
	var response *transport.Error
	if !errors.As(err, &response) || response.StatusCode != http.StatusBadRequest {
		return false
	}
	// Follow the response back to the registry GET. A CDN can reject the
	// redirected blob, while a token exchange returning 400 is terminal.
	req := response.Request
	if req == nil {
		return false
	}
	for req.Response != nil && req.Response.Request != nil {
		req = req.Response.Request
	}
	u := blobURL(blob)
	return req.Method == http.MethodGet && req.URL.Host == u.Host && req.URL.Path == u.Path
}

func (c Client) rangeClient(ctx context.Context, repo name.Repository) (*http.Client, error) {
	auth := authn.Anonymous
	if c.Keychain != nil {
		var err error
		auth, err = authn.Resolve(ctx, c.Keychain, repo)
		if err != nil {
			return nil, err
		}
	}
	base := c.Transport
	if base == nil {
		base = remote.DefaultTransport
	}
	tr, err := transport.NewWithContext(ctx, repo.Registry, auth, base, []string{repo.Scope(transport.PullScope)})
	if err != nil {
		return nil, err
	}
	return &http.Client{Transport: tr, CheckRedirect: checkBlobRedirect}, nil
}

func checkBlobRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many protected snapshot redirects")
	}
	allowHTTP := req.URL.Scheme == "http" && via[len(via)-1].URL.Scheme == "http"
	if req.URL.User != nil || (req.URL.Scheme != "https" && !allowHTTP) {
		return errors.New("unsafe protected snapshot redirect")
	}
	origin := via[0].URL
	if req.URL.Host != origin.Host || req.URL.Scheme != origin.Scheme {
		req.Header.Del("Authorization")
		req.Header.Del("Cookie")
	}
	// Signed CDN URLs can contain credentials in the query string.
	req.Header.Del("Referer")
	if req.URL.Hostname() != origin.Hostname() {
		// Keep go-containerregistry's redirect policy for private IP literals.
		if ip := net.ParseIP(req.URL.Hostname()); ip != nil && (ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsPrivate() || ip.IsUnspecified()) {
			return errors.New("protected snapshot redirect points to a private address")
		}
	}
	return nil
}

func (c Client) copyBlobRanges(ctx context.Context, blob name.Digest, size int64, dst io.Writer) error {
	client, err := c.rangeClient(ctx, blob.Context())
	if err != nil {
		return rangeRequestFailure(blob, "", err)
	}
	for start := int64(0); start < size; {
		length := min(c.blobRangeSize(), size-start)
		if err := copyBlobRange(ctx, client, blob, start, length, size, dst); err != nil {
			return err
		}
		start += length
	}
	return nil
}

// Start each range at the registry so every redirect carries a fresh signed
// URL. Only the verified number of bytes can be written to the staging file.
func copyBlobRange(ctx context.Context, client *http.Client, blob name.Digest, start, length, size int64, dst io.Writer) (resultErr error) {
	span := fmt.Sprintf("%d-%d", start, start+length-1)
	u := blobURL(blob)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return rangeRequestFailure(blob, span, err)
	}
	req.Header.Set("Range", "bytes="+span)
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return rangeRequestFailure(blob, span, err)
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusPartialContent {
		// An ignored Range can return the entire object. Never read the body
		// as error text or expose a signed URL in the diagnostic.
		return rangeRequestFailure(blob, span, &transport.Error{StatusCode: resp.StatusCode, Request: resp.Request})
	}
	if err := checkContentRange(resp.Header.Values("Content-Range"), fmt.Sprintf("bytes %s/%d", span, size)); err != nil {
		return err
	}
	if resp.ContentLength >= 0 && resp.ContentLength != length {
		return fmt.Errorf("protected snapshot range %s has incorrect Content-Length: expected %d bytes, received %d", span, length, resp.ContentLength)
	}
	body := contextReader{ctx, resp.Body}
	n, err := io.Copy(dst, io.LimitReader(body, length))
	if err != nil {
		return fmt.Errorf("protected snapshot range %s failed after %d of %d bytes: %w", span, n, length, err)
	}
	if n != length {
		return fmt.Errorf("protected snapshot range %s truncated: expected %d bytes, received %d: %w", span, length, n, io.ErrUnexpectedEOF)
	}
	n, err = io.Copy(io.Discard, io.LimitReader(body, 1))
	if err != nil {
		return err
	}
	if n != 0 {
		return fmt.Errorf("protected snapshot range %s exceeds %d bytes", span, length)
	}
	return nil
}

// A signed endpoint may send arbitrary header text. Display only the bounded
// numeric interval and total, even when a range is syntactically incorrect.
var numericContentRange = regexp.MustCompile(`(?i)^bytes [0-9]{1,19}-[0-9]{1,19}/[0-9]{1,19}$`)

func checkContentRange(values []string, want string) error {
	var received string
	switch len(values) {
	case 0:
		received = "no header"
	case 1:
		if strings.EqualFold(values[0], want) {
			return nil
		}
		received = "a malformed header"
		if numericContentRange.MatchString(values[0]) {
			received = strconv.Quote(strings.ToLower(values[0]))
		}
	default:
		received = fmt.Sprintf("%d headers", len(values))
	}
	return fmt.Errorf("protected snapshot range response has invalid Content-Range: expected %q, received %s", want, received)
}

func rangeRequestFailure(blob name.Digest, span string, cause error) error {
	d := registryFailure("range download", blob, cause)
	d.CauseSensitive = true // authentication errors and redirects may contain credentials
	if span == "" {
		return d
	}
	d.Fields = append(d.Fields, diagnostic.Field{Label: "byte range", Value: span})
	var response *transport.Error
	if errors.As(cause, &response) {
		d.Fields = append(d.Fields, diagnostic.Field{Label: "expected HTTP status", Value: "206"}, diagnostic.Field{Label: "received HTTP status", Value: strconv.Itoa(response.StatusCode)})
	}
	return d
}
