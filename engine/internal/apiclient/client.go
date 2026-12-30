// Пакет apiclient выполняет запросы к API от имени сервисов движка.
package apiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ratcker/OpenPage-n/engine/internal/logging"
)

// StatusError сохраняет код отказа без заголовков и тела ответа.
type StatusError int

func (e StatusError) Error() string   { return "HTTP " + strconv.Itoa(int(e)) }
func (e StatusError) HTTPStatus() int { return int(e) }

type Client struct {
	baseURL string
	token   string
	http    http.Client
}

func New(baseURL, token string, timeout time.Duration) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Hostname() == "" || u.User != nil || strings.ContainsAny(baseURL, "?#") {
		return nil, errors.New("укажите HTTP- или HTTPS-адрес API без учётных данных, параметров запроса и фрагмента")
	}
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r >= 127 }) {
		return nil, errors.New("токен API должен состоять из печатных символов ASCII без пробелов")
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"), token: token,
		http: http.Client{
			Timeout:       timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Do возвращает ответ вызывающему коду, который проверяет статус и закрывает тело ответа.
func (c *Client) Do(ctx context.Context, method, path string, payload any, headers http.Header) (*http.Response, error) {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, errors.New("не удалось закодировать данные запроса к API")
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("не удалось сформировать запрос к API")
	}
	if headers != nil {
		req.Header = headers.Clone()
	}
	if logging.RequestID(ctx) == "" {
		ctx = logging.WithRequest(ctx, req.Header.Get("X-Request-ID"))
	}
	req.Header.Set("X-Request-ID", logging.RequestID(ctx))
	req.Header.Set("Authorization", "Bearer "+c.token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err == nil {
		return resp, nil
	}
	// Исходная ошибка транспорта может содержать URL и учётные данные.
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, context.DeadlineExceeded
	}
	return nil, errors.New("не удалось выполнить запрос к API")
}

// ReadJSON принимает один документ. Пробелы после него тоже входят в лимит.
func ReadJSON(body io.Reader, dst any, limit int64, strict bool) error {
	r := &io.LimitedReader{R: body, N: limit + 1}
	dec := json.NewDecoder(r)
	if strict {
		dec.DisallowUnknownFields()
	}
	if dec.Decode(dst) != nil || dec.Decode(new(json.RawMessage)) != io.EOF || r.N == 0 {
		return errors.New("ответ API некорректен или превышает допустимый размер")
	}
	return nil
}
