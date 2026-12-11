import React, { useState } from "react";
import { Button, Tooltip } from "antd";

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
// A disabled button gets no mouse events from the browser. The tooltip still
// opens because antd wraps a disabled Button it is given in a span that hears
// the mouse for it, which is why the Button is the Tooltip's direct child.
export default function IconButton({ icon, label, onFocus, onBlur, ...props }) {
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  if (!label) throw new Error("IconButton needs a label");
  return (
    <Tooltip title={label} open={hovered || focused} onOpenChange={setHovered}>
      <Button
        aria-label={label}
        icon={icon}
        {...props}
        onFocus={(event) => {
          setFocused(event.target.matches(":focus-visible"));
          onFocus?.(event);
        }}
        onBlur={(event) => {
          setFocused(false);
          onBlur?.(event);
        }}
      />
    </Tooltip>
  );
}
