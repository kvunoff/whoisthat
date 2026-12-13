package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

// subscriptionSource is either a fully read body (URI subscriptions) or a
// streaming JSON reader. Exactly one of Whole/reader is set.
type subscriptionSource struct {
	Resp        *http.Response
	URL         string
	NotModified bool
	JSON        bool
	Array       bool
	Whole       string
	body        io.ReadCloser
	reader      *bufio.Reader
}

func (s *subscriptionSource) Reader() *bufio.Reader { return s.reader }

func (s *subscriptionSource) Close() error {
	if s.body != nil {
		return s.body.Close()
	}
	return nil
}

// openSubscription follows the same /json-first order as the whole-body path.
// A JSON candidate stays streaming; a non-JSON candidate is read under the
// 64 MiB limit and returned as Whole.
func openSubscription(ctx context.Context, group structs.Group) (*subscriptionSource, error) {
	if jsonURL, ok := subscriptionJSONURL(group.SubscriptionUrl); ok {
		src, err := openSubscriptionURL(ctx, group, jsonURL)
		if err == nil {
			if src.NotModified || src.JSON {
				return src, nil
			}
			_ = src.Close()
		}
	}
	return openSubscriptionURL(ctx, group, group.SubscriptionUrl)
}

func openSubscriptionURL(ctx context.Context, group structs.Group, rawURL string) (*subscriptionSource, error) {
	etag := ""
	lastModified := ""
	if group.SubValidatorURL != "" && rawURL == group.SubValidatorURL {
		etag = group.SubETag
		lastModified = group.SubLastModified
	}

	resp, err := doSubscriptionRequest(ctx, rawURL, etag, lastModified)
	if errors.Is(err, errNotModified) {
		return &subscriptionSource{Resp: resp, URL: rawURL, NotModified: true}, nil
	}
	if err != nil {
		return nil, err
	}

	body := newIdleTimeoutReader(resp.Body, subIdleTimeout)
	reader := bufio.NewReaderSize(body, 64*1024)
	isJSON, isArray, err := sniffJSONPrefix(reader)
	if err != nil && !errors.Is(err, io.EOF) {
		_ = body.Close()
		return nil, err
	}
	if isJSON {
		return &subscriptionSource{Resp: resp, URL: rawURL, JSON: true, Array: isArray, body: body, reader: reader}, nil
	}
	if resp.ContentLength > maxSubBytes {
		_ = body.Close()
		return nil, fmt.Errorf("subscription body exceeds %d MiB", maxSubBytes>>20)
	}

	whole, err := readLimitedBody(reader, maxSubBytes)
	_ = body.Close()
	if err != nil {
		return nil, err
	}
	return &subscriptionSource{Resp: resp, URL: rawURL, Whole: string(whole)}, nil
}

func doSubscriptionRequest(ctx context.Context, subscriptionURL, etag, lastModified string) (*http.Response, error) {
	if err := utils.ValidateSubscriptionURL(subscriptionURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", subscriptionURL, nil)
	if err != nil {
		return nil, fmt.Errorf("invalid subscription URL")
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}

	cfg := appconfig.GetConfig()
	if cfg.HwidEnabled && cfg.Hwid != "" {
		req.Header.Set("x-hwid", cfg.Hwid)
		req.Header.Set("x-device-os", appconfig.Platform())
		req.Header.Set("x-ver-os", appconfig.KernelVersion())
		req.Header.Set("x-device-model", appconfig.DistroModel())
	}
	req.Header.Set("user-agent", cfg.UserAgent)

	resp, err := subClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("subscription request failed: %w", sanitizeTransportError(err))
	}
	if resp.StatusCode == http.StatusNotModified {
		return resp, errNotModified
	}
	if resp.StatusCode != 200 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp, nil
}

// subscriptionCheckRedirect applies the transport policy to every hop and
// drops identifying headers when the host changes. Go copies the initial
// request headers to each redirect, so without this the HWID and the previous
// URL (Referer) follow a provider redirect to a third party.
func subscriptionCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if err := utils.ValidateSubscriptionURL(req.URL.String()); err != nil {
		return err
	}
	if req.Header != nil {
		req.Header.Del("Referer")
	}
	if len(via) == 0 || strings.EqualFold(req.URL.Hostname(), via[0].URL.Hostname()) {
		return nil
	}

	var ua string
	if len(via) > 0 && via[0].Header != nil {
		ua = via[0].Header.Get("User-Agent")
	}
	clear(req.Header)
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("User-Agent", ua)
	return nil
}

func sniffJSONPrefix(r *bufio.Reader) (bool, bool, error) {
	for i := 0; i < 4096; i++ {
		b, err := r.Peek(1)
		if err != nil {
			return false, false, err
		}
		switch b[0] {
		case 0xEF:
			if prefix, err := r.Peek(3); err == nil && len(prefix) == 3 &&
				prefix[0] == 0xEF && prefix[1] == 0xBB && prefix[2] == 0xBF {
				_, _ = r.Discard(3)
				continue
			}
			return false, false, nil
		case ' ', '\t', '\r', '\n':
			_, _ = r.Discard(1)
			continue
		case '[':
			return true, true, nil
		case '{':
			return true, false, nil
		default:
			return false, false, nil
		}
	}
	return false, false, nil
}

// readLimitedBody is kept here for the non-JSON path and its unit test.
func readLimitedBody(r io.Reader, limit int64) ([]byte, error) {
	bodyBytes, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read subscription body: %w", err)
	}
	if int64(len(bodyBytes)) > limit {
		return nil, fmt.Errorf("subscription body exceeds %d MiB", limit>>20)
	}
	return bodyBytes, nil
}
