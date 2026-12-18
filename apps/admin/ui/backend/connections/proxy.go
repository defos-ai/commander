package connections

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
)

func (h *Handler) proxy(w http.ResponseWriter, r *http.Request) {
	if !proxyMethod(r.Method) {
		methodNotAllowed(w, "GET, HEAD, POST, PUT, DELETE")
		return
	}
	target, err := normalizeBase(r.URL.Query().Get("url"))
	if err != nil {
		fail(w, http.StatusBadRequest, "Invalid API URL.")
		return
	}
	key := target.String()
	upstream, client := h.resolveTarget(target)
	address, public, ok := proxyEndpoint(upstream, r)
	if !ok {
		fail(w, http.StatusBadRequest, "Invalid API endpoint.")
		return
	}
	id := sessionID(r)
	value, ok := h.proxyCredentials(w, id, key, public)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		failRequestBody(w, err, "API request is too large.", "Could not read API request.")
		return
	}
	request, err := newProxyRequest(r, address, body, value)
	if err != nil {
		fail(w, http.StatusBadRequest, "Invalid API request.")
		return
	}
	// Both clients from resolveTarget enforce apiDialer checks before connecting;
	// private access is limited to configured mappings and local API discovery.
	response, err := client.Do(request)
	if err != nil {
		if failUnsafeTarget(w, err) {
			return
		}
		fail(w, http.StatusBadGateway, "API request did not complete. Check its outcome before retrying a command.")
		return
	}
	defer response.Body.Close()
	if unsupportedRedirect(response.StatusCode) {
		fail(w, http.StatusBadGateway, "API redirects are not supported.")
		return
	}
	if response.StatusCode == http.StatusUnauthorized && value != nil {
		h.sessions.remove(id, key, value)
	}
	copyProxyResponse(w, r, response)
}

func proxyMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodPost || method == http.MethodPut || method == http.MethodDelete
}

// proxyEndpoint rejects invalid paths and writes to public endpoints.
func proxyEndpoint(upstream *url.URL, r *http.Request) (*url.URL, bool, bool) {
	address, public, err := endpoint(upstream, r.URL.Query().Get("path"))
	if err != nil || (public && r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return nil, false, false
	}
	return address, public, true
}

// proxyCredentials returns nil credentials for public endpoints and writes the
// sign-in response when a protected endpoint has no saved session.
func (h *Handler) proxyCredentials(w http.ResponseWriter, id, key string, public bool) (*credentials, bool) {
	if public {
		return nil, true
	}
	value := h.sessions.get(id, key)
	if value == nil {
		fail(w, http.StatusUnauthorized, "Sign in to this API.")
		return nil, false
	}
	return value, true
}

func newProxyRequest(r *http.Request, address *url.URL, body []byte, value *credentials) (*http.Request, error) {
	request, err := http.NewRequestWithContext(r.Context(), r.Method, address.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"Accept", "Content-Type", "Range", "If-Range", "If-None-Match", "If-Modified-Since"} {
		if header := r.Header.Get(name); header != "" {
			request.Header.Set(name, header)
		}
	}
	if value != nil {
		request.SetBasicAuth(value.username, value.password)
	}
	return request, nil
}

func unsupportedRedirect(status int) bool {
	return status >= 300 && status < 400 && status != http.StatusNotModified
}

func copyProxyResponse(w http.ResponseWriter, r *http.Request, response *http.Response) {
	for _, name := range []string{"Content-Type", "Content-Length", "Content-Encoding", "Content-Disposition", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified", "Retry-After"} {
		if header := response.Header.Get(name); header != "" {
			w.Header().Set(name, header)
		}
	}
	w.WriteHeader(response.StatusCode)
	if r.Method != http.MethodHead {
		if _, err := io.Copy(w, response.Body); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}
