// focusIsVisible says whether the browser would draw a focus ring on the
// element that has just been focused: after Tab, yes; after a click, no.
//
// A browser from before :focus-visible does not answer, it rejects the
// selector. The caller is a focus handler, which must not die of it, and the
// keyboard user who needs the name of an icon button most must still get it,
// so the answer then is yes. The cost falls on a mouse user in such a browser,
// whose click leaves the name showing until the focus moves on.
export function focusIsVisible(element) {
  try {
    return element.matches(":focus-visible");
  } catch {
    return true;
  }
}
