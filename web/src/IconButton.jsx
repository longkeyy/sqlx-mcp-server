import React, { useEffect, useState } from "react";
import { Button, Tooltip } from "antd";
import { focusIsVisible } from "./focusVisible.mjs";

// IconButton is a button that shows only an icon. label is its name for
// screen readers (aria-label) and, for everyone else, a tooltip. A button
// without a name could not be told apart from its neighbours, so a missing
// label is an error, not a blank button.
//
// The tooltip is open while the pointer is over the button and while the
// button has the keyboard's focus. Only the browser knows whose focus it is:
// :focus-visible matches after Tab but not after a click, and not when antd
// hands the focus back to the button that opened a dialog, unless the dialog
// was closed with the keyboard. antd's own focus trigger treats every focus
// alike, and would leave the name hanging over the page after a mouse user
// closed a dialog, so the open state is kept here.
//
// Escape hides the tooltip without moving the pointer or the focus (WCAG
// 1.4.13). It stays hidden until what showed it, the pointer or the focus, has
// left and come back.
//
// Which events a disabled button gets is left to the browser. Some give it
// none, and none to what is inside it either, so a tooltip that listens to the
// button never opens. antd does not cover for this: its Tooltip listens to
// pointer events, which Chromium and WebKit deliver to a disabled button, and
// to mouse events, some of which React withholds from one, mouseenter among
// them. A disabled button is therefore wrapped in a span that listens in its
// place, and style.css lets the pointer through the button to the span.
export default function IconButton({ icon, label, onFocus, onBlur, ...props }) {
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const [dismissed, setDismissed] = useState(false);
  const wanted = hovered || focused;
  useEffect(() => {
    if (!wanted) {
      setDismissed(false);
      return undefined;
    }
    const dismiss = (event) => {
      if (event.key !== "Escape") return;
      setDismissed(true);
      // Tooltip tells of a pointer that leaves only while its tooltip is open,
      // and this one has just been closed. A pointer kept here would never be
      // let go of: the keyboard would get no tooltip and this listener would
      // stay. The pointer is told again when it comes back.
      setHovered(false);
    };
    // In the capture phase: a dialog that closes on Escape keeps the key from
    // reaching anything that listens after it.
    document.addEventListener("keydown", dismiss, true);
    return () => document.removeEventListener("keydown", dismiss, true);
  }, [wanted]);
  if (!label) throw new Error("IconButton needs a label");
  const button = (
    <Button
      aria-label={label}
      icon={icon}
      {...props}
      onFocus={(event) => {
        setFocused(focusIsVisible(event.target));
        onFocus?.(event);
      }}
      onBlur={(event) => {
        setFocused(false);
        onBlur?.(event);
      }}
    />
  );
  return (
    <Tooltip
      title={label}
      open={wanted && !dismissed}
      onOpenChange={(open) => {
        setHovered(open);
        if (open) setDismissed(false);
      }}
    >
      {props.disabled ? (
        <span className="icon-button-disabled">{button}</span>
      ) : (
        button
      )}
    </Tooltip>
  );
}
