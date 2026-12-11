package lebrel

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The free picture lane.
//
// lebrel.ai serves a free picture endpoint next to the encrypted chat one:
// `POST /api/hub/picture`, plain JSON authenticated by the session cookie. It
// spends the account's daily picture allowance (20/day, reset at 00:00 UTC),
// which the upstream meters SEPARATELY from the 20 chat turns — spending a
// picture does not move the chat counter, and the reverse. That is the reason
// the pool keeps a second counter and a second rotation for this lane.
//
// The endpoint accepts only three size words (`square`, `portrait`,
// `landscape`); any other value falls back to the upstream default. The answer
// is a `data:image/webp;base64,…` URI under `picture.image`, with the seed and
// (usually) the pixel dimensions alongside it.

// ImageResult is one generated picture.
type ImageResult struct {
	// B64 is the base64 payload of the image, without the data URI prefix.
	B64 string
	// Mime is the media type named by the data URI (image/webp in practice).
	Mime string
	// Width and Height are the picture's pixel dimensions. They are the
	// upstream's own figures when it sent them, else the size's nominal
	// dimensions.
	Width  int
	Height int
	// Seed is the seed the upstream used, when it reported one.
	Seed int
}

// ErrImagesExhausted is returned when an account has no pictures left today.
//
// It is a property of the ACCOUNT's picture allowance, not of the pool: the
// caller parks that one account for the picture lane and tries the next one.
var ErrImagesExhausted = errors.New("lebrel: the account is out of pictures until the daily reset")

// ErrImageRefused is returned when the upstream refuses to make the picture.
//
// The refusal is about the request (the prompt, the content), so trying the
// next account would buy the same answer.
var ErrImageRefused = errors.New("lebrel: the upstream refused this picture")

// PictureError is the upstream's picture-lane refusal.
//
// It carries the upstream code so a client sees the same vocabulary the web
// client uses (`pictures_day_used`, `picture_refused`, `picture_failed`), and
// the reset instant when the upstream names one, so the caller can park the
// account until exactly then instead of guessing.
type PictureError struct {
	// Code is the upstream's machine-readable code.
	Code string
	// Message is a human-readable description.
	Message string
	// RetryAt is when the allowance resets, when the upstream said so.
	RetryAt time.Time
}

// Error implements the error interface.
func (e *PictureError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("lebrel: %s", e.Code)
	}
	if e.Code != "" {
		return fmt.Sprintf("lebrel: %s (%s)", e.Message, e.Code)
	}
	return "lebrel: " + e.Message
}

// Is lets errors.Is find the package's picture sentinels.
func (e *PictureError) Is(target error) bool {
	switch target {
	case ErrImagesExhausted:
		return e.Code == "pictures_day_used"
	case ErrImageRefused:
		return e.Code == "picture_refused"
	}
	return false
}

// imageDimensions is the nominal pixel size of each upstream size word.
var imageDimensions = map[string][2]int{
	"square":    {1024, 1024},
	"portrait":  {832, 1216},
	"landscape": {1216, 832},
}

// NormalizeImageSize maps a requested size onto the upstream's vocabulary.
//
// The endpoint understands three words and nothing else: a `1024x1792` is not
// rejected, it is silently served at the default (portrait). The mapping here
// is explicit so an OpenAI-shaped `size` lands on the orientation the caller
// asked for instead of the default, and an unknown value falls back to the
// upstream default (portrait).
func NormalizeImageSize(size string) string {
	switch strings.ToLower(strings.TrimSpace(size)) {
	case "square", "1:1", "1024x1024", "512x512", "256x256":
		return "square"
	case "portrait", "9:16", "1024x1792", "1024x1536", "832x1216":
		return "portrait"
	case "landscape", "16:9", "1792x1024", "1536x1024", "1216x832":
		return "landscape"
	}
	// A WxH the caller made up: derive the orientation from it, so a
	// `900x1600` still reads as portrait instead of the default.
	if w, h, ok := parseImageDimensions(size); ok {
		switch {
		case w > h:
			return "landscape"
		case h > w:
			return "portrait"
		default:
			return "square"
		}
	}
	return "portrait"
}

// parseImageDimensions reads a "WxH" size into two positive integers.
func parseImageDimensions(size string) (int, int, bool) {
	raw := strings.ToLower(strings.TrimSpace(size))
	raw = strings.ReplaceAll(raw, "*", "x")
	left, right, ok := strings.Cut(raw, "x")
	if !ok {
		return 0, 0, false
	}
	width, errW := strconv.Atoi(strings.TrimSpace(left))
	height, errH := strconv.Atoi(strings.TrimSpace(right))
	if errW != nil || errH != nil || width <= 0 || height <= 0 {
		return 0, 0, false
	}
	return width, height, true
}

// imageResponse is the upstream's answer to a picture request.
type imageResponse struct {
	Picture struct {
		Status  string `json:"status"`
		Image   string `json:"image"`
		Preview string `json:"preview"`
		Seed    int    `json:"seed"`
		Width   int    `json:"width"`
		Height  int    `json:"height"`
	} `json:"picture"`
	Wall imageWall `json:"wall"`
}

// imageWall is the upstream's allowance banner. A `ways` entry with
// `way:"wait"` names the instant the allowance comes back, in epoch
// milliseconds.
type imageWall struct {
	Kind  string `json:"kind"`
	Thing string `json:"thing"`
	Ways  []struct {
		Way   string `json:"way"`
		Until int64  `json:"until"`
	} `json:"ways"`
}

// retryAt returns the reset instant the wall names, or the zero time.
func (w imageWall) retryAt() time.Time {
	var newest int64
	for _, way := range w.Ways {
		if way.Until > newest {
			newest = way.Until
		}
	}
	if newest <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(newest)
}

// GenerateImage runs one picture on one account through the free endpoint.
//
// The caller spends the allowance: this method does not touch the pool. A
// `limit` answer returns ErrImagesExhausted (with the reset instant in the
// PictureError), a refusal returns ErrImageRefused, and a stale session comes
// back as an *UpstreamError matching ErrSessionExpired, exactly like Chat.
func (c *Client) GenerateImage(ctx context.Context, cookies map[string]string, prompt, size string, seed int) (*ImageResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return nil, fmt.Errorf("lebrel: a picture needs a prompt")
	}
	// The upstream caps the prompt at 4,000 characters. Cutting here keeps
	// a long prompt from being refused for a reason the caller cannot see.
	if len(prompt) > 4000 {
		prompt = prompt[:4000]
	}
	normalized := NormalizeImageSize(size)
	payload := map[string]any{"prompt": prompt, "size": normalized}
	if seed > 0 {
		payload["seed"] = seed
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("lebrel: encode the picture request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+ImagePath, bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("lebrel: build the picture request: %w", err)
	}
	c.applyHeaders(req, cookies)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("lebrel: send the picture request: %w", err)
	}
	defer resp.Body.Close()
	// A 1024x1216 webp is a few hundred KB; base64 inflates it by a third.
	// 32 MB is far above any real picture and still a hard bound.
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("lebrel: read the picture response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		code, message := extractError(body)
		return nil, &UpstreamError{StatusCode: resp.StatusCode, Code: code, Message: message, Body: body}
	}

	var doc imageResponse
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("lebrel: decode the picture response: %w", err)
	}
	pic := doc.Picture
	switch pic.Status {
	case "ready", "locked":
		// A `locked` answer is a veiled preview: the upstream made a low
		// resolution copy and wants payment for the full one. It is not a
		// usable free result, so it is reported as a refusal rather than
		// handed to the caller as if it were the picture they asked for.
		if pic.Status == "locked" {
			return nil, &PictureError{Code: "picture_locked", Message: "the free allowance does not cover this picture"}
		}
		uri := strings.TrimSpace(pic.Image)
		if uri == "" {
			return nil, &PictureError{Code: "picture_failed", Message: "the upstream returned no picture"}
		}
		b64, mime, err := decodeImageDataURI(uri)
		if err != nil {
			return nil, &PictureError{Code: "picture_failed", Message: err.Error()}
		}
		width, height := pic.Width, pic.Height
		if width <= 0 || height <= 0 {
			width, height = imageDimensions[normalized][0], imageDimensions[normalized][1]
		}
		usedSeed := pic.Seed
		if usedSeed == 0 {
			usedSeed = seed
		}
		return &ImageResult{B64: b64, Mime: mime, Width: width, Height: height, Seed: usedSeed}, nil
	case "limit":
		return nil, &PictureError{
			Code:    "pictures_day_used",
			Message: "today's pictures are used up",
			RetryAt: doc.Wall.retryAt(),
		}
	case "refused":
		return nil, &PictureError{Code: "picture_refused", Message: "the upstream will not make this picture"}
	default:
		return nil, &PictureError{Code: "picture_failed", Message: "the picture was not made"}
	}
}

// decodeImageDataURI splits a `data:<mime>;base64,<payload>` URI.
//
// The payload is passed through rather than decoded and re-encoded: the caller
// wants the base64 string, and a decode round trip would double the picture's
// memory on the small box the gateway runs on for no gain.
func decodeImageDataURI(uri string) (b64, mime string, err error) {
	const prefix = "data:"
	if !strings.HasPrefix(uri, prefix) {
		return "", "", fmt.Errorf("the picture did not arrive as a data URI")
	}
	rest := uri[len(prefix):]
	meta, payload, ok := strings.Cut(rest, ",")
	if !ok || !strings.HasSuffix(meta, ";base64") {
		return "", "", fmt.Errorf("the picture data URI is malformed")
	}
	mime = strings.TrimSuffix(meta, ";base64")
	if mime == "" {
		mime = "image/webp"
	}
	if strings.TrimSpace(payload) == "" {
		return "", "", fmt.Errorf("the picture data URI carried no bytes")
	}
	return payload, mime, nil
}
