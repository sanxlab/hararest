package googlelens

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"

	"github.com/sanxlab/hararest/go/internal/apperr"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

// askWorker sends the picture to the operator's worker. Its address may be
// private, so the guard against such addresses does not apply.
func (s *Service) askWorker(ctx context.Context, picture []byte, mode string) (json.RawMessage, error) {
	request, err := s.workerRequest(ctx, picture, mode)
	if err != nil {
		return nil, err
	}
	status, body, err := s.send(request)
	switch {
	case errors.Is(err, netguard.ErrTooLarge):
		return nil, apperr.New(502, "Google Lens response exceeded the size limit.")
	case err != nil && ctx.Err() != nil:
		return nil, apperr.New(504, "Google Lens search timed out. Try again later.")
	case err != nil:
		if failure, ok := errors.AsType[*url.Error](err); ok {
			err = failure.Err // Without the address.
		}
		slog.Warn("Google Lens worker request failed", "error", err)
		return nil, apperr.New(503, "Google Lens worker is unavailable.")
	}

	var answer struct {
		Status, Detail any
		Data           json.RawMessage
	}
	invalid := apperr.New(502, "Google Lens worker returned an invalid response.")
	if json.Unmarshal(body, &answer) != nil {
		return nil, invalid
	}
	if status < 200 || status > 299 {
		if !slices.Contains([]int{400, 401, 413, 415, 422, 503, 504}, status) {
			status = 502
		}
		detail, _ := answer.Detail.(string)
		return nil, apperr.New(status, cmp.Or(detail, "Google Lens worker is temporarily unavailable."))
	}
	if answer.Status != "success" || !complete(answer.Data, mode) {
		return nil, invalid
	}
	return answer.Data, nil
}

func (s *Service) workerRequest(ctx context.Context, picture []byte, mode string) (*http.Request, error) {
	settings := s.settings
	if settings.WorkerToken == "" {
		return nil, apperr.New(503, "Google Lens worker authentication is not configured.")
	}
	if (settings.AccessID == "") != (settings.AccessSecret == "") {
		return nil, apperr.New(503, "Cloudflare Access credentials are incomplete.")
	}
	address, err := netguard.ParseURL(settings.WorkerURL)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Host == "" || address.User != nil {
		return nil, apperr.New(503, "Google Lens worker URL is invalid.")
	}
	address = address.JoinPath("api/google-lens")
	query := address.Query()
	query.Set("mode", mode)
	address.RawQuery = query.Encode()

	request, err := http.NewRequestWithContext(ctx, "POST", address.String(), bytes.NewReader(picture))
	if err != nil {
		return nil, err
	}
	for name, value := range map[string]string{
		"Authorization": "Bearer " + settings.WorkerToken, "Content-Type": "image/jpeg",
		"Accept": "*/*", "Accept-Language": "*", "Sec-Fetch-Mode": "cors", "User-Agent": "node",
	} {
		request.Header.Set(name, value)
	}
	if settings.AccessID != "" {
		request.Header.Set("CF-Access-Client-Id", settings.AccessID)
		request.Header.Set("CF-Access-Client-Secret", settings.AccessSecret)
	}
	return request, nil
}

func (s *Service) send(request *http.Request) (status int, body []byte, err error) {
	response, err := s.client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err = netguard.ReadLimited(response, maxAnswer)
	return response.StatusCode, body, err
}
