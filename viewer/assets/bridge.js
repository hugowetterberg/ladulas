// The bridge is the only thing the viewer talks to, and it is always the page's
// own origin: on iOS a WKWebView scheme handler and on Android a WebView
// request interceptor, each handing the same method, path and body to the same
// Go code. The viewer does not know or care which — that is what makes one
// bundle serve both phones.
//
// Two calls are left: the request, for its diff, and the rest of a diff the
// request carried only part of. The rest of the API is still served — the
// phones' native screens and the desktop's frontend.API call it directly — but
// nothing in the bundle asks for it since the desktop's screens left (§12).

const base = "/api/v1";

async function call(method, path, body) {
  const options = { method, headers: { Accept: "application/json" } };

  if (body !== undefined) {
    options.headers["Content-Type"] = "application/json";
    options.body = JSON.stringify(body);
  }

  const response = await fetch(base + path, options);

  if (response.status === 204) {
    return null;
  }

  const text = await response.text();
  let payload = null;

  if (text) {
    try {
      payload = JSON.parse(text);
    } catch {
      payload = null;
    }
  }

  if (!response.ok) {
    const error = new Error((payload && payload.error) || response.statusText);
    error.status = response.status;
    throw error;
  }

  return payload;
}

export const bridge = {
  request: (id) => call("GET", "/requests/" + encodeURIComponent(id)),

  // The rest of a diff the request only carried part of (§5). An empty path
  // asks for the whole thing; a path asks for one file of it.
  diff: (id, path) =>
    call("POST", "/requests/" + encodeURIComponent(id) + "/diff", {
      path: path || "",
    }),
};
