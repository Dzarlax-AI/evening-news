package transport

import (
	"errors"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// Page.windowOpen can arrive after navigation starts. Sandbox openers at commit.
// Even with allow-same-origin, Chromium rejects document.domain assignments
// with SecurityError. Publisher CSP and the separate download denial still apply.
const nativeWorkerPolicy = "worker-src 'none'; connect-src https:; sandbox allow-scripts allow-same-origin " +
	"allow-forms allow-downloads allow-top-navigation allow-modals allow-orientation-lock " +
	"allow-pointer-lock allow-presentation allow-storage-access-by-user-activation"

// Preserve the publisher allowance from the original 64 KiB combined limit.
// Changes to the fixed policy must not consume publisher bytes.
const nativePublisherHeaderLimit = 64*1024 - len("Content-Security-Policy") - len("worker-src 'none'; connect-src https:")

type nativeResponseHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type nativeFetchPaused struct {
	NetworkID string `json:"networkId"`
	ID        string `json:"requestId"`
	FrameID   string `json:"frameId"`
	Request   struct {
		URL string `json:"url"`
	} `json:"request"`
	ResourceType        string                 `json:"resourceType"`
	ResponseStatusCode  *int                   `json:"responseStatusCode"`
	ResponseStatusText  string                 `json:"responseStatusText"`
	ResponseHeaders     []nativeResponseHeader `json:"responseHeaders"`
	ResponseErrorReason string                 `json:"responseErrorReason"`
}

func nativeFetchPatterns() []any {
	return []any{
		map[string]any{"urlPattern": "*", "requestStage": "Request"},
		map[string]any{"urlPattern": "*", "resourceType": "Document", "requestStage": "Response"},
	}
}

// Other 3xx responses can commit a document, including a redirect status
// without a destination. Never resume those without the sandbox.
func nativeResponseWithoutDocument(status int, headers []nativeResponseHeader) bool {
	switch status {
	case 204, 205:
		return true
	case 301, 302, 303, 307, 308:
		for _, h := range headers {
			if strings.EqualFold(h.Name, "Location") {
				return strings.TrimSpace(h.Value) != ""
			}
		}
	}
	return false
}

// Validate publisher metadata before bounded body replay. The additional CSP
// composes with publisher policies; replay normalizes decoded-body framing.
func nativeWorkerPolicyParams(event nativeFetchPaused) (map[string]any, error) {
	failure := func() (map[string]any, error) {
		return nil, &nativeEventFailure{"response_policy_invalid", errors.Join(ErrNativePolicy, ErrNativeOwnershipLost)}
	}
	if event.ID == "" || len(event.ID) > 256 || event.ResourceType != "Document" || event.ResponseStatusCode == nil || *event.ResponseStatusCode < 200 || *event.ResponseStatusCode > 599 || event.ResponseErrorReason != "" || event.ResponseHeaders == nil || len(event.ResponseHeaders) > 255 || len(event.ResponseStatusText) > 256 || strings.ContainsAny(event.ResponseStatusText, "\r\n\x00") {
		return failure()
	}
	size := 0
	for _, header := range event.ResponseHeaders {
		size += len(header.Name) + len(header.Value)
		if size > nativePublisherHeaderLimit || !httpguts.ValidHeaderFieldName(header.Name) || !httpguts.ValidHeaderFieldValue(header.Value) {
			return failure()
		}
	}
	headers := make([]nativeResponseHeader, len(event.ResponseHeaders), len(event.ResponseHeaders)+1)
	copy(headers, event.ResponseHeaders)
	headers = append(headers, nativeResponseHeader{"Content-Security-Policy", nativeWorkerPolicy})
	params := map[string]any{"requestId": event.ID, "responseCode": *event.ResponseStatusCode, "responseHeaders": headers}
	// HTTP/2 has no reason phrase. Supplying an explicit empty phrase is invalid
	// in CDP; omitting it lets the browser use its status-code default.
	if event.ResponseStatusText != "" {
		params["responsePhrase"] = event.ResponseStatusText
	}
	return params, nil
}
