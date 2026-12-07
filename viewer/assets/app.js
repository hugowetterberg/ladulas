// The viewer's entry point.
//
// Two things are served from here, and the query string is what tells them apart.
//
// A **pane** is one thing, opened by a host that draws everything around it: an
// approval prompt in its own popup window (/?request=<id>), that request's diff on
// its own (/?diff=<id>) for a phone that drew the card natively (decision O), and
// the unlock panel (/?unlock=1) for a host that wants only that.
//
// Everything else is the **shell**: the desktop application's own window, with a
// sidebar and a screen beside it (decision AA). It reads its screen from the
// fragment, so moving around inside it is not a page load.
//
// So a webview that can only open URLs, which is all of them, needs nothing else
// to drive the viewer.

import { el } from "./dom.js";
import { bridge } from "./bridge.js";
import { renderDiff, attachDiffFetch } from "./diff.js";
import { renderPrompt } from "./prompt.js";
import { renderUnlock } from "./lock.js";
import { runShell } from "./shell.js";

const root = document.getElementById("root");
const params = new URLSearchParams(location.search);
const requestID = params.get("request");
const diffID = params.get("diff");
const unlock = params.get("unlock");

function show(...children) {
  root.className = "";
  root.replaceChildren(...children);
}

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

// renderPromptPane is the popup: one request, in a window of its own, which is how
// a desktop asks (decision AA). Closing it without answering is a refusal, and the
// host is the half that knows that — this is the card and the buttons.
async function renderPromptPane() {
  let request;

  try {
    request = await bridge.request(requestID);
  } catch (error) {
    showMessage(
      error.status === 404
        ? "This request is no longer waiting for an answer."
        : "The request could not be loaded: " + error.message,
    );

    return;
  }

  const prompt = renderPrompt(request, (decision, error) => {
    if (error) {
      showMessage("The answer did not go through: " + error.message);

      return;
    }

    showMessage(decision === "approve" ? "Approved." : "Denied.");
  });

  show(prompt.card);

  // The popup is the card and nothing else, and the card now ends in a footer
  // pinned to the bottom of the page. The page's own bottom padding would leave
  // that footer floating above a strip of background with the card's rounded
  // edge behind it, so here the card runs to the window's bottom and the footer
  // sits on its edge. Only this pane: everywhere else the padding is right.
  root.className = "prompt";

  // Escape denies. Closing the window without answering denies too, on the host
  // side: a request that goes unanswered is never an approval.
  document.addEventListener("keydown", (event) => {
    if (event.key === "Escape") {
      prompt.answer("deny", 0);
    }
  });

  // Focus without scrolling. The footer is pinned, so there is nothing to scroll
  // to in order to reach it — and a window that opened part-way down the commit
  // because something in it took focus is a window whose first screen was never
  // read.
  prompt.focus.focus({ preventScroll: true });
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

async function renderUnlockPane() {
  try {
    show(renderUnlock(await bridge.lockState(), () => {
      location.href = "/";
    }));
  } catch (error) {
    showMessage("The store could not be reached: " + error.message);
  }
}

if (unlock) {
  renderUnlockPane();
} else if (requestID) {
  renderPromptPane();
} else if (diffID) {
  renderDiffPane();
} else {
  runShell(root);
}
