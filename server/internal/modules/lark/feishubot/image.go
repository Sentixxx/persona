package feishubot

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"path"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/botcard"
)

// UploadImage uploads a message/card image (PNG, JPEG, WebP, or GIF, <= 5 MiB) to Feishu's
// /open-apis/im/v1/images endpoint and returns its validated image_key for Card JSON 2.0 img
// components. Never trusts file extensions or caller MIME headers; sniffs real magic bytes.
func (c *Client) UploadImage(ctx context.Context, filename string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", &APIError{Op: "upload image", Msg: "image data is empty"}
	}
	if len(data) > botcard.MaxUploadImageBytes {
		return "", fmt.Errorf("%w: exceeds %d MiB", ErrTooLarge, botcard.MaxUploadImageBytes>>20)
	}
	_, ext, ok := botcard.DetectImageMIME(data)
	if !ok {
		return "", &APIError{Op: "upload image", Msg: "unsupported image format (want PNG, JPEG, WebP, or GIF)"}
	}
	safeName := sanitizeUploadImageName(filename, ext)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("image_type", "message"); err != nil {
		return "", err
	}
	part, err := form.CreateFormFile("image", safeName)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := form.Close(); err != nil {
		return "", err
	}
	var out struct {
		Key string `json:"image_key"`
	}
	if err := c.callBody(ctx, "upload image", http.MethodPost, "/open-apis/im/v1/images", body.Bytes(), form.FormDataContentType(), &out, false); err != nil {
		return "", err
	}
	if !botcard.ValidImageKey(out.Key) {
		return "", fmt.Errorf("feishu upload image: invalid or empty image_key")
	}
	return out.Key, nil
}

func sanitizeUploadImageName(raw, ext string) string {
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || r == '"' || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, base)
	stem := strings.TrimSuffix(base, path.Ext(base))
	stem = strings.Trim(strings.TrimSpace(stem), ".")
	if stem == "" {
		stem = "evidence"
	}
	if runes := []rune(stem); len(runes) > 48 {
		stem = string(runes[:48])
	}
	return stem + ext
}
