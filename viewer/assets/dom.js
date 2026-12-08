// Element construction. Everything the viewer renders goes through here, and
// everything here sets textContent: a commit message, a diff line and a branch
// name are all text somebody else chose, and assigning markup anywhere in this
// bundle would be a way to run it. A test in the package asserts that none of
// the markup-assigning APIs appear in these files at all.

export function el(tag, className, text) {
  const node = document.createElement(tag);

  if (className) {
    node.className = className;
  }

  if (text !== undefined && text !== null) {
    node.textContent = String(text);
  }

  return node;
}

export function append(parent, ...children) {
  for (const child of children) {
    if (child) {
      parent.append(child);
    }
  }

  return parent;
}
