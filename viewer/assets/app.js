// The viewer's entry point.
//
// The bundle is one pane now: a request's diff, at /?diff=<id>, for a phone that
// draws the card natively and pushes this for the change (decision O). It used to
// be every screen of the desktop as well — the approval popup at /?request=<id>,
// the unlock panel at /?unlock=1, and the application window at / with its screen
// in the fragment — until the desktop drew itself in Fyne (decision BB) and those
// went (§12). Anything but ?diff= says so rather than guessing.

import { el } from "./dom.js";
import { bridge } from "./bridge.js";
import { renderDiff, attachDiffFetch } from "./diff.js";

const root = document.getElementById("root");
const params = new URLSearchParams(location.search);
const diffID = params.get("diff");

// hosted says the screen around this pane is the shell's rather than the bundle's,
// which is true of the one pane a native host pushes: the diff. It takes the
// page's own background away so that what shows through the webview is the
// surface the shell drew, and the two match in light and dark appearance without
// either having to know the other's colours.
function hosted() {
  document.body.classList.add("hosted");
}

function showMessage(text) {
  root.className = "loading";
  root.replaceChildren(el("p", null, text));
}

// renderDiffPane is the diff and nothing else — no card, no buttons.
//
// It is what a host that draws the card itself opens (decision O): iOS draws the
// request natively and pushes this for the change, because a diff is a document and
// rendering documents is what a webview is for. The parsing has already happened in
// Go either way, so both hosts are looking at the same files, hunks and typed
// lines.
async function renderDiffPane() {
  let request;

  try {
    request = await bridge.request(diffID);
  } catch (error) {
    showMessage(
      error.status === 404
        ? "This request is no longer waiting for an answer."
        : "The request could not be loaded: " + error.message,
    );

    return;
  }

  const diff = request.git && request.git.diff;

  if (!diff) {
    showMessage("This request carries no diff.");

    return;
  }

  hosted();
  root.className = "diff-only";
  root.replaceChildren(attachDiffFetch(renderDiff(diff), request, diff));
}

if (diffID) {
  renderDiffPane();
} else {
  showMessage("Nothing to show: this page shows a request's diff, at /?diff=<id>.");
}
