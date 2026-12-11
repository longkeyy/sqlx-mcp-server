import React from "react";
import { Button, Tooltip } from "antd";

// IconButton is a button that shows only an icon. label is its name for
// screen readers (aria-label) and, for everyone else, a tooltip that opens on
// hover and on keyboard focus. A button without a name could not be told apart
// from its neighbours, so a missing label is an error, not a blank button.
//
// A disabled button gets no mouse events from the browser. The tooltip still
// opens because antd wraps a disabled Button it is given in a span that hears
// the mouse for it, which is why the Button is the Tooltip's direct child.
export default function IconButton({ icon, label, ...props }) {
  if (!label) throw new Error("IconButton needs a label");
  return (
    <Tooltip title={label} trigger={["hover", "focus"]}>
      <Button aria-label={label} icon={icon} {...props} />
    </Tooltip>
  );
}
