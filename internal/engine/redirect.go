package engine

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"gometer/internal/config"
)

var errRedirectBodyLimit = errors.New("redirect response body limit exceeded")
var errRedirectHopLimit = errors.New("redirect hop limit exceeded")

type redirectObservation struct {
	base         http.RoundTripper
	limit, bytes int64
	roundTrips   int64
	exceeded     bool
}

func (s *redirectObservation) RoundTrip(req *http.Request) (*http.Response, error) {
	if s.exceeded {
		return nil, errRedirectBodyLimit
	}
	s.roundTrips++
	response, err := s.base.RoundTrip(req)
	if response != nil {
		response.Body = &redirectBody{ReadCloser: response.Body, state: s}
	}
	return response, err
}

type redirectBody struct {
	io.ReadCloser
	state *redirectObservation
}

func (body *redirectBody) Read(buffer []byte) (int, error) {
	s := body.state
	if s.exceeded {
		return 0, errRedirectBodyLimit
	}
	remaining := s.limit + 1 - s.bytes
	if int64(len(buffer)) > remaining {
		buffer = buffer[:remaining]
	}
	n, err := body.ReadCloser.Read(buffer)
	s.bytes += int64(n)
	if s.bytes > s.limit {
		s.exceeded = true
		return n, errRedirectBodyLimit
	}
	return n, err
}

func (r *runner) doRequest(client *http.Client, req *http.Request, policy *config.Redirects) (*http.Response, *redirectObservation, error) {
	if policy == nil || !policy.Follow {
		response, err := client.Do(req)
		return response, nil, err
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	state := &redirectObservation{base: base, limit: r.plan.MaxResponseBytes}
	copy := *client
	copy.Transport = state
	copy.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) > policy.MaxHops {
			return errRedirectHopLimit
		}
		if _, err := config.ValidateURL(next.URL.String()); err != nil {
			return errors.New("invalid redirect URL")
		}
		original := via[0].URL
		if !strings.EqualFold(next.URL.Scheme, original.Scheme) || !strings.EqualFold(next.URL.Host, original.Host) {
			for _, name := range []string{"Authorization", "Proxy-Authorization", "Cookie"} {
				next.Header.Del(name)
			}
			next.Host = ""
		}
		return nil
	}
	response, err := copy.Do(req)
	r.redirectHops.Add(max(0, state.roundTrips-1))
	return response, state, err
}
