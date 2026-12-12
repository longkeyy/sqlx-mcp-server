import { test, expect } from "@playwright/test";

// The management UI shows what its controls do as icons. Each icon button still
// has a name for screen readers (its aria-label) and shows that name as a
// tooltip, on hover and on keyboard focus. Words stay where they are the
// information: headings, field labels, data and error messages. Only /api is
// mocked; the page comes from the real server at BASE_URL.

const refused = "dial tcp 10.0.0.9:3306: connection refused";
const secret = "sqlmcp_" + "0a".repeat(32);
// What signing in gives: a session, as the server issues them.
const session = "sqlsess_" + "ab".repeat(32);
const adminPassword = "correct horse battery";
const instances = [
  { id: "app", name: "App", memo: "primary", source: "managed", status: "unknown" },
  { id: "ext", name: "External", memo: "", source: "external", status: "available" },
  { id: "down", name: "Down", memo: "", source: "managed", status: "unavailable" },
];
const tokens = [
  { id: "t1", name: "reader", allow_execute: false, all_instances: true, instances: [], created_at: "2026-12-10T00:00:00Z" },
  { id: "t2", name: "writer", allow_execute: true, all_instances: false, instances: ["app"], created_at: "2026-12-10T00:00:00Z" },
];

// mockApi answers the management API. With requireToken it answers 401 until a
// request carries the session that signing in gives. Deleting an instance
// removes it from the list the page loads next, as the real API does.
async function mockApi(page, { requireToken = false } = {}) {
  let defaultInstance = "";
  let present = [...instances];
  await page.route("**/api/**", async (route) => {
    const r = route.request(),
      u = new URL(r.url());
    // Signing in needs no session: the page asks how, then does it.
    if (u.pathname === "/api/admin/status")
      return route.fulfill({ json: { state: "ready", password: true } });
    if (u.pathname === "/api/admin/login")
      return r.postDataJSON().password === adminPassword
        ? route.fulfill({
            json: { token: session, expires_at: "2099-01-01T00:00:00Z" },
          })
        : route.fulfill({ status: 401, json: { error: "incorrect password" } });
    if (requireToken && r.headers().authorization !== "Bearer " + session)
      return route.fulfill({ status: 401, json: { error: "unauthorized" } });
    let data = {},
      status = 200;
    if (u.pathname === "/api/instances") data = { instances: present };
    else if (u.pathname.startsWith("/api/instances/") && r.method() === "DELETE")
      present = present.filter((i) => "/api/instances/" + i.id !== u.pathname);
    else if (u.pathname === "/api/tokens" && r.method() === "POST") {
      status = 201;
      data = { ...tokens[0], id: "t3", name: r.postDataJSON().name, token: secret };
    } else if (u.pathname === "/api/tokens") data = { tokens };
    else if (u.pathname === "/api/settings/default")
      defaultInstance = r.postDataJSON().instance;
    else if (u.pathname === "/api/settings")
      data = { default_instance: defaultInstance };
    else if (u.pathname === "/api/connection/test") data = { ok: true };
    else if (u.pathname === "/api/instances/app/connection")
      data = { dsn: "postgres://admin@db.internal:5432/app", has_secret: true };
    else if (u.pathname === "/api/instances/down/connection") {
      status = 422;
      data = { error: "this connection cannot be shown without its secrets" };
    } else if (u.pathname === "/api/instances/app/test") data = { ok: true };
    else if (u.pathname === "/api/instances/down/test")
      data = { ok: false, error: refused };
    else if (u.pathname === "/api/instances/app/objects")
      data = {
        objects: [
          { name: "users", type: "table" },
          { name: "active_users", type: "view" },
        ],
        next_cursor: "more",
      };
    await route.fulfill({ status, json: data });
  });
}

const tooltip = (page, name) =>
  page.locator(".ant-tooltip").filter({ hasText: new RegExp(`^${name}$`) });

// expectShown waits until the tooltip is fully drawn. antd mounts it with no
// size and no opacity, aligns it, and only then fades it in, so a check made
// before that finds an element that is not there yet: "visible" is true a
// moment too early, and "hidden" is true for a tooltip that has yet to come.
async function expectShown(page, name) {
  await expect(tooltip(page, name), `${name}: tooltip`).toBeVisible();
  await expect(tooltip(page, name), `${name}: tooltip drawn`).toHaveCSS("opacity", "1");
}

// noTooltip says that no tooltip at all is showing. One that something has
// just asked for does not show at once: the pointer waits 0.1 s, the popup is
// sized a few frames later and it fades in over about 0.13 s (measured: drawn
// in full 0.24 s after the pointer arrived; the focus shows one with no wait).
// So finding none right away proves nothing. The page is given 0.3 s and
// thirty frames, whichever takes longer, and the count is taken after that.
// Pair it with a check that the same tooltip does show when it should, or it
// could pass for a locator that never matches.
async function noTooltip(page, where) {
  await page.evaluate(
    () =>
      new Promise((resolve) => {
        const start = performance.now();
        let frames = 0;
        const tick = () =>
          ++frames >= 30 && performance.now() - start >= 300
            ? resolve()
            : requestAnimationFrame(tick);
        requestAnimationFrame(tick);
      }),
  );
  await expect(page.locator(".ant-tooltip:visible"), where).toHaveCount(0);
}

// swallowDisabledMouse makes the page behave like a browser that tells nobody
// about the mouse over a disabled control, itself and what is inside it
// alike. Which events a disabled button gets is left to the browser: Chromium
// and WebKit deliver pointer events to it, so a tooltip that listens to the
// button itself would pass here without being any use in a browser that does
// not. Anything aimed at a disabled button, or at something inside one, is
// stopped before the page hears it.
function swallowDisabledMouse() {
  const stop = (event) => {
    const target = event.target;
    if (target instanceof Element && target.closest("button:disabled"))
      event.stopImmediatePropagation();
  };
  for (const type of [
    "mouseover",
    "mouseout",
    "mouseenter",
    "mouseleave",
    "mousemove",
    "pointerover",
    "pointerout",
    "pointerenter",
    "pointerleave",
    "pointermove",
  ])
    window.addEventListener(type, stop, true);
}

// expectIconButton checks one icon button: it has the name, shows no words,
// holds one icon, and its name appears as a tooltip while the pointer is over
// it. The pointer goes to the button itself, disabled or not, where a user's
// pointer lands; a disabled button hears nothing (see swallowDisabledMouse),
// so its tooltip has to come from the element around it, and the pointer is
// let through to that element, so force skips only the check that the
// button itself is what receives it.
async function expectIconButton(page, button, name) {
  await expect(button, `${name}: name`).toHaveAccessibleName(name);
  await expect(button, `${name}: no words`).toHaveText("");
  await expect(button.locator(".anticon"), `${name}: icon`).toHaveCount(1);
  await button.hover({ force: await button.isDisabled() });
  await expectShown(page, name);
  await page.mouse.move(0, 0);
  await expect(tooltip(page, name), `${name}: tooltip closes`).toBeHidden();
}

// namelessButtons lists the buttons the accessibility tree shows without a
// name. The tree is the browser's own reckoning of names, so a button named by
// its label, aria-label or content counts as named.
async function namelessButtons(page) {
  const tree = await page.locator("body").ariaSnapshot();
  return tree
    .split("\n")
    .filter((line) => /^\s*- button(\s+\[[^\]]+\])*:?\s*$/.test(line));
}

// dialogOpen waits until the open dialog has settled. It grows into place
// under the pointer, and antd moves the focus into it only when it is done;
// a button hovered sooner has moved away by the time the tooltip would show.
async function dialogOpen(page) {
  const dialog = page.getByRole("dialog");
  await expect(dialog.locator(":focus")).toHaveCount(1);
  return dialog;
}

// closeDialog dismisses the open dialog with its Close button. Escape would do
// it too, but antd only moves the focus into a dialog when it has finished
// opening, and Escape is heard from there alone: a key pressed sooner is lost.
async function closeDialog(page) {
  const dialog = page.getByRole("dialog");
  await dialog.getByRole("button", { name: "Close" }).click();
  await expect(dialog).toBeHidden();
}

const open = async (page, options) => {
  await mockApi(page, options);
  await page.addInitScript(swallowDisabledMouse);
  await page.goto(process.env.BASE_URL);
};

test("the actions of an instance are icon buttons", async ({ page }) => {
  await open(page);
  const row = page.getByTestId("instance-row-app");
  await expect(row).toBeVisible();
  for (const [id, name] of [
    ["instance-test", "Test connection"],
    ["instance-default", "Set default"],
    ["instance-browse", "Browse schema"],
    ["instance-edit", "Edit"],
    ["instance-delete", "Delete"],
  ])
    await expectIconButton(page, row.getByTestId(id), name);
});

// tabTo presses Tab until the button has the focus, so the focus gets there the
// way a keyboard user's does and the browser counts it as the keyboard's.
async function tabTo(page, button, presses = 15) {
  for (let i = 0; i < presses; i++) {
    if (await button.evaluate((el) => el === document.activeElement)) return;
    await page.keyboard.press("Tab");
  }
  await expect(button).toBeFocused();
}

test("a keyboard user gets the tooltip too", async ({ page }) => {
  await open(page);
  await expect(page.getByTestId("instance-row-app")).toBeVisible();
  await page.keyboard.press("Tab");
  await expect(page.getByTestId("nav-instances")).toBeFocused();
  await expectShown(page, "Instances");
});

test("the tooltip follows the keyboard focus from button to button", async ({
  page,
}) => {
  await open(page);
  await expect(page.getByTestId("instance-row-app")).toBeVisible();
  const instancesNav = page.getByTestId("nav-instances"),
    tokensNav = page.getByTestId("nav-tokens");
  await page.keyboard.press("Tab");
  await expect(instancesNav).toBeFocused();
  await expectShown(page, "Instances");
  // Tab off: the name goes with the focus, and the next button shows its own.
  await page.keyboard.press("Tab");
  await expect(tokensNav).toBeFocused();
  await expectShown(page, "Access tokens");
  await expect(tooltip(page, "Instances")).toBeHidden();
  await page.keyboard.press("Shift+Tab");
  await expect(instancesNav).toBeFocused();
  await expectShown(page, "Instances");
  await expect(tooltip(page, "Access tokens")).toBeHidden();
});

test("Enter on a focused icon button acts, and the tooltip stays with the focus", async ({
  page,
}) => {
  await open(page);
  await expect(page.getByTestId("instance-row-app")).toBeVisible();
  const tokensNav = page.getByTestId("nav-tokens");
  await tabTo(page, tokensNav);
  await expectShown(page, "Access tokens");
  await page.keyboard.press("Enter");
  await expect(tokensNav).toHaveAttribute("aria-current", "page");
  await expect(tokensNav).toBeFocused();
  await expectShown(page, "Access tokens");
});

// WCAG 1.4.13: what a hover or a focus shows can be dismissed without moving
// the pointer or the focus.
test("Escape hides the tooltip of the focused button and leaves the focus", async ({
  page,
}) => {
  await open(page);
  await expect(page.getByTestId("instance-row-app")).toBeVisible();
  const nav = page.getByTestId("nav-instances");
  await page.keyboard.press("Tab");
  await expect(nav).toBeFocused();
  await expectShown(page, "Instances");
  await page.keyboard.press("Escape");
  await expect(tooltip(page, "Instances")).toBeHidden();
  await expect(nav).toBeFocused();
  await noTooltip(page, "it stays hidden while the focus stays");
  // Leaving and coming back by the keyboard shows it again.
  await page.keyboard.press("Tab");
  await page.keyboard.press("Shift+Tab");
  await expect(nav).toBeFocused();
  await expectShown(page, "Instances");
});

test("Escape hides the tooltip the pointer opened until the pointer comes back", async ({
  page,
}) => {
  await open(page);
  const edit = page.getByTestId("instance-row-app").getByTestId("instance-edit");
  await edit.hover();
  await expectShown(page, "Edit");
  await page.keyboard.press("Escape");
  await expect(tooltip(page, "Edit")).toBeHidden();
  // Moving about over the button does not bring it back.
  const box = await edit.boundingBox();
  await page.mouse.move(box.x + 3, box.y + 3);
  await noTooltip(page, "it stays hidden under the pointer");
  // Leaving and coming back does.
  await page.mouse.move(0, 0);
  await edit.hover();
  await expectShown(page, "Edit");
});

// The pointer opens the tooltip, Escape hides it and the pointer goes away
// with nobody told: a tooltip that is hidden is not open, so there is no
// closing to report. What is left of the pointer must not keep the keyboard,
// which is a new way in, from getting the tooltip.
test("Escape under the pointer does not keep the tooltip from the keyboard later", async ({
  page,
}) => {
  await open(page);
  await expect(page.getByTestId("instance-row-app")).toBeVisible();
  const nav = page.getByTestId("nav-instances");
  await nav.hover();
  await expectShown(page, "Instances");
  await page.keyboard.press("Escape");
  await expect(tooltip(page, "Instances")).toBeHidden();
  await page.mouse.move(0, 0);
  await tabTo(page, nav);
  await expectShown(page, "Instances");
});

// And the other way round: a pointer coming to the button the focus is on is a
// new way in, and shows the tooltip the focus had hidden.
test("the pointer shows the tooltip that Escape hid from the focus", async ({
  page,
}) => {
  await open(page);
  await expect(page.getByTestId("instance-row-app")).toBeVisible();
  const nav = page.getByTestId("nav-instances");
  await tabTo(page, nav);
  await expectShown(page, "Instances");
  await page.keyboard.press("Escape");
  await expect(tooltip(page, "Instances")).toBeHidden();
  await nav.hover();
  await expectShown(page, "Instances");
});

// Escape is for the tooltips that are showing. A button that no longer has one
// must not hear it, or its tooltip would be hidden the moment it is shown again.
test("Escape pressed once the focus has moved on does not hide the tooltip it returns to", async ({
  page,
}) => {
  await open(page);
  await expect(page.getByTestId("instance-row-app")).toBeVisible();
  const instancesNav = page.getByTestId("nav-instances"),
    tokensNav = page.getByTestId("nav-tokens");
  await page.keyboard.press("Tab");
  await expect(instancesNav).toBeFocused();
  await expectShown(page, "Instances");
  await page.keyboard.press("Tab");
  await expect(tokensNav).toBeFocused();
  await expectShown(page, "Access tokens");
  await page.keyboard.press("Escape");
  await expect(tooltip(page, "Access tokens")).toBeHidden();
  await page.keyboard.press("Shift+Tab");
  await expect(instancesNav).toBeFocused();
  await expectShown(page, "Instances");
});

test("Escape still closes a dialog while the tooltip of a button in it shows", async ({
  page,
}) => {
  await open(page);
  await page.getByTestId("instance-row-app").getByTestId("instance-delete").click();
  const dialog = await dialogOpen(page);
  await page.getByTestId("confirm-delete").hover();
  await expectShown(page, "Confirm");
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(tooltip(page, "Confirm")).toBeHidden();
});

// Whatever takes Escape for itself, as an open list or a dialog does, keeps the
// key from going any further. The tooltip has to hear it all the same, or the
// first Escape would close the list and leave the name showing. The page here
// is made to do just that, in its body.
test("Escape hides the tooltip even when something else takes the key", async ({
  page,
}) => {
  await open(page);
  await expect(page.getByTestId("instance-row-app")).toBeVisible();
  await page.evaluate(() =>
    document.body.addEventListener("keydown", (event) => {
      if (event.key === "Escape") event.stopPropagation();
    }),
  );
  await page.keyboard.press("Tab");
  await expect(page.getByTestId("nav-instances")).toBeFocused();
  await expectShown(page, "Instances");
  await page.keyboard.press("Escape");
  await expect(tooltip(page, "Instances")).toBeHidden();
});

// A browser from before :focus-visible refuses the selector. The button's own
// focus handler must not be the casualty, and the keyboard user still gets the
// name.
test("a browser that cannot tell :focus-visible still shows the tooltip on focus", async ({
  page,
}) => {
  await page.addInitScript(() => {
    const matches = Element.prototype.matches;
    Element.prototype.matches = function (selector) {
      if (selector === ":focus-visible")
        throw new SyntaxError(`'${selector}' is not a valid selector`);
      return matches.apply(this, arguments);
    };
  });
  await open(page);
  await expect(page.getByTestId("instance-row-app")).toBeVisible();
  await page.keyboard.press("Tab");
  await expect(page.getByTestId("nav-instances")).toBeFocused();
  await expectShown(page, "Instances");
});

// antd gives the focus back to the button that opened a dialog once the dialog
// is closed. A mouse user did not focus that button with the keyboard, the
// pointer is elsewhere, and nothing would close a tooltip opened by the focus,
// so the name would hang over the page until the next click.
test("a tooltip does not stay open after a dialog closes", async ({ page }) => {
  await open(page);
  const remove = page
    .getByTestId("instance-row-app")
    .getByTestId("instance-delete");
  await remove.click();
  await dialogOpen(page);
  await closeDialog(page);
  await expect(remove).toBeFocused();
  // Park the pointer away from every button: only the focus could open one.
  await page.mouse.move(0, 0);
  await noTooltip(page, "no tooltip after a dialog closed with the mouse");
  // The same check does see a tooltip when the keyboard puts the focus there.
  await page.keyboard.press("Tab");
  await page.keyboard.press("Shift+Tab");
  await expect(remove).toBeFocused();
  await expectShown(page, "Delete");
});

// Closed with the keyboard, the dialog gives back a keyboard focus, and the
// button it lands on shows its name as it does for any keyboard focus.
test("a dialog closed with the keyboard hands back a focus that shows the tooltip", async ({
  page,
}) => {
  await open(page);
  const remove = page
    .getByTestId("instance-row-app")
    .getByTestId("instance-delete");
  await tabTo(page, remove);
  await expectShown(page, "Delete");
  await page.keyboard.press("Enter");
  const dialog = await dialogOpen(page);
  // The focus has gone into the dialog, and the name with it.
  await expect(tooltip(page, "Delete")).toBeHidden();
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(remove).toBeFocused();
  await expectShown(page, "Delete");
});

// The button that confirms is gone with its dialog, and the focus it had with
// it. A tooltip that went on showing would hang over the page, with nothing
// left that could close it.
test("deleting from the keyboard leaves no tooltip behind", async ({ page }) => {
  await open(page);
  const row = page.getByTestId("instance-row-app");
  await tabTo(page, row.getByTestId("instance-delete"));
  await page.keyboard.press("Enter");
  await dialogOpen(page);
  const confirm = page.getByTestId("confirm-delete");
  await tabTo(page, confirm);
  await expectShown(page, "Confirm");
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog")).toBeHidden();
  await expect(row).toBeHidden();
  await noTooltip(page, "no tooltip after the dialog closed");
});

test("the header is icons and marks the current page", async ({ page }) => {
  await open(page);
  const instancesNav = page.getByTestId("nav-instances"),
    tokensNav = page.getByTestId("nav-tokens");
  await expectIconButton(page, instancesNav, "Instances");
  await expectIconButton(page, tokensNav, "Access tokens");
  await expectIconButton(
    page,
    page.getByTestId("admin-change-password"),
    "Change password",
  );
  await expectIconButton(page, page.getByTestId("admin-sign-out"), "Sign out");
  await expect(instancesNav).toHaveAttribute("aria-current", "page");
  await expect(tokensNav).not.toHaveAttribute("aria-current", "page");
  await tokensNav.click();
  await expect(tokensNav).toHaveAttribute("aria-current", "page");
  await expect(instancesNav).not.toHaveAttribute("aria-current", "page");
  // The heading keeps its words, and its icon adds none to its name.
  await expect(
    page.getByRole("heading", { name: "Access tokens", exact: true }),
  ).toBeVisible();
});

// Colour alone cannot be what tells the current page from the others
// (WCAG 1.4.1): some readers cannot tell the colours apart, and forced colours
// replace them all. antd's buttons animate every change of style over 0.2 s,
// so each check retries until the style has arrived.
test("the current page is marked by more than colour", async ({ page }) => {
  await open(page);
  const instancesNav = page.getByTestId("nav-instances"),
    tokensNav = page.getByTestId("nav-tokens");
  await expect(instancesNav).toHaveAttribute("aria-current", "page");
  // A bar along the bottom edge, drawn inside the button so that nothing moves.
  await expect(instancesNav).toHaveCSS("box-shadow", /inset/);
  await expect(tokensNav).not.toHaveCSS("box-shadow", /inset/);
  await tokensNav.click();
  await expect(tokensNav).toHaveAttribute("aria-current", "page");
  await expect(tokensNav).toHaveCSS("box-shadow", /inset/);
  await expect(instancesNav).not.toHaveCSS("box-shadow", /inset/);
  // Forced colours drop shadows; the thicker border is what stays.
  await page.emulateMedia({ forcedColors: "active" });
  await expect(tokensNav).toHaveCSS("border-bottom-width", "3px");
  await expect(instancesNav).toHaveCSS("border-bottom-width", "1px");
});

test("connection state is an icon that says what it means", async ({ page }) => {
  await open(page);
  const row = (id) => page.getByTestId("instance-row-" + id);
  const mark = (id) => row(id).getByTestId("instance-status");
  await expect(mark("app")).toHaveAccessibleName("Not tested");
  await expect(mark("ext")).toHaveAccessibleName("Available");
  // A failure is read on the page, not found by hovering.
  await expect(mark("down")).toContainText("Unavailable");
  await row("app").getByTestId("instance-test").click();
  await expect(mark("app")).toHaveAttribute("data-status", "success");
  await expect(mark("app")).toHaveAccessibleName("Connected");
  await row("down").getByTestId("instance-test").click();
  await expect(mark("down")).toContainText(refused);
});

test("list connection tests show progress, duration, retries and HTTP failures", async ({ page }) => {
  await open(page);
  let release;
  let calls = 0;
  await page.route("**/api/instances/app/test", async (route) => {
    calls++;
    if (calls < 3) {
      await new Promise((resolve) => { release = resolve; });
      await route.fulfill({ json: { ok: true, latency_ms: 12 } });
    } else {
      await route.fulfill({ status: 503, json: { error: "Test service unavailable" } });
    }
  });
  const row = page.getByTestId("instance-row-app");
  const button = row.getByTestId("instance-test");
  const result = row.getByTestId("instance-status");
  for (let n = 1; n <= 2; n++) {
    await button.click();
    await expect(result).toContainText("Testing…");
    await expect(button).toBeDisabled();
    await expect(page.getByTestId("instance-row-down").getByTestId("instance-test")).toBeEnabled();
    await expect.poll(() => calls).toBe(n);
    release();
    await expect(result).toContainText("Connected · 12 ms");
    await expect(button).toBeEnabled();
  }
  await button.click();
  await expect(result).toContainText("Test service unavailable");
  await expect(button).toBeEnabled();
});

test("a filled star marks the default instance", async ({ page }) => {
  await open(page);
  const row = (id) => page.getByTestId("instance-row-" + id);
  const star = (id) => row(id).getByTestId("instance-default");
  const state = (id) => row(id).getByTestId("instance-default-state");
  await expect(state("app")).toHaveAttribute("data-default", "false");
  await expect(star("app")).toHaveAccessibleName("Set default");
  await expect(star("app").locator(".icon-default")).toHaveCount(0);
  await star("app").click();
  await expect(state("app")).toHaveAttribute("data-default", "true");
  await expect(star("app")).toHaveAccessibleName("Default instance");
  await expect(star("app").locator(".icon-default")).toHaveCount(1);
  await expect(state("ext")).toHaveAttribute("data-default", "false");
});

test("an instance set up outside the UI cannot be edited or deleted", async ({
  page,
}) => {
  await open(page);
  const row = page.getByTestId("instance-row-ext");
  for (const [id, name] of [
    ["instance-edit", "Edit"],
    ["instance-delete", "Delete"],
  ]) {
    const button = row.getByTestId(id);
    await expect(button).toBeDisabled();
    await expectIconButton(page, button, name);
  }
});

// What a disabled button hears is left to the browser, so its tooltip comes
// from an element around it. That element must not change how the row looks.
test("a disabled icon button sits where an enabled one does and shows its cursor", async ({
  page,
}) => {
  await open(page);
  const row = page.getByTestId("instance-row-ext");
  await expect(row).toBeVisible();
  const enabled = await row.getByTestId("instance-browse").boundingBox();
  for (const id of ["instance-edit", "instance-delete"]) {
    const box = await row.getByTestId(id).boundingBox();
    expect(box.y, `${id}: top`).toBe(enabled.y);
    expect(box.width, `${id}: width`).toBe(enabled.width);
    expect(box.height, `${id}: height`).toBe(enabled.height);
    // Whatever is under the pointer there tells the user it is not available.
    const cursor = await page.evaluate(
      ([x, y]) => getComputedStyle(document.elementFromPoint(x, y)).cursor,
      [box.x + box.width / 2, box.y + box.height / 2],
    );
    expect(cursor, `${id}: cursor`).toBe("not-allowed");
  }
});

test("the schema listing marks each object and pages with an icon", async ({
  page,
}) => {
  await open(page);
  await page.getByTestId("instance-row-app").getByTestId("instance-browse").click();
  await expect(page.getByTestId("table-row-users")).toContainText("users");
  await expect(page.getByTestId("table-row-active_users")).toContainText("active_users");
  await expectIconButton(page, page.getByTestId("table-next"), "Next page");
});

test("table details clear old columns and ignore a superseded failure", async ({ page }) => {
  await open(page);
  let release;
  await page.route("**/api/instances/app/objects/describe?*", async (route) => {
    const q = new URL(route.request().url()).searchParams;
    if (q.get("object_name") === "users") {
      await route.fulfill({ json: { object: { name: "users" }, columns: [{ name: "user_id" }] } });
    } else {
      await new Promise((resolve) => { release = resolve; });
      await route.fulfill({ status: 400, json: { error: "Cannot read view metadata" } });
    }
  });
  await page.getByTestId("instance-row-app").getByTestId("instance-browse").click();
  await page.getByTestId("table-row-users").click();
  await expect(page.getByTestId("table-columns")).toContainText("user_id");
  await page.getByTestId("table-row-active_users").click();
  await expect(page.getByTestId("metadata-progress")).toBeVisible();
  await expect(page.getByTestId("table-columns")).toHaveCount(0);
  await expect.poll(() => !!release).toBe(true);
  await page.getByTestId("table-row-users").click();
  await expect(page.getByTestId("table-columns")).toContainText("user_id");
  const old = page.waitForResponse((r) => r.url().includes("object_name=active_users"));
  release();
  await (await old).finished();
  await expect(page.getByTestId("metadata-error")).toHaveCount(0);
  await expect(page.getByTestId("table-columns")).toContainText("user_id");
  release = null;
  await page.getByTestId("table-row-active_users").click();
  await expect.poll(() => !!release).toBe(true);
  release();
  await expect(page.getByTestId("metadata-error")).toContainText("Cannot read view metadata");
  await expect(page.getByTestId("table-columns")).toHaveCount(0);
});

test("real PostgreSQL structure works without table SELECT permission", async ({ page }) => {
  const token = process.env.ADMIN_TOKEN;
  if (!token) throw Error("ADMIN_TOKEN is required for the local backend");
  await page.addInitScript((value) => localStorage.setItem("sqlx-admin-token", value), token);
  await page.goto(process.env.BASE_URL);
  const row = page.getByTestId("instance-row-meta");
  await expect(row).toBeVisible();
  await row.getByTestId("instance-test").click();
  await expect(row.getByTestId("instance-status")).toContainText("Connected");
  await row.getByTestId("instance-browse").click();
  await page.getByTestId("table-row-items").filter({ hasText: "sales.items" }).click();
  await expect(page.getByTestId("table-columns")).toContainText("sales_id");
  await page.getByTestId("table-row-Report.Items").click();
  await expect(page.getByTestId("table-columns")).toContainText("report_id");
  await page.getByTestId("table-row-summary").click();
  await expect(page.getByTestId("table-columns")).toContainText("definition");
  await expect(page.getByTestId("metadata-error")).toHaveCount(0);
});

test("token rows keep their words and get icon buttons", async ({ page }) => {
  await open(page);
  await page.getByTestId("nav-tokens").click();
  await expectIconButton(page, page.getByTestId("token-add"), "Create token");
  const reader = page.getByTestId("token-row-reader"),
    writer = page.getByTestId("token-row-writer");
  await expect(reader).toContainText("Read only");
  await expect(writer).toContainText("Allow writes");
  await expect(reader.getByTestId("token-scope")).toHaveText("All instances");
  await expect(writer.getByTestId("token-scope")).toHaveText("app");
  await expectIconButton(page, reader.getByTestId("token-revoke"), "Revoke");
});

test("the dialogs submit with icons and keep their explanations", async ({
  page,
}) => {
  await open(page);
  const dialog = page.getByRole("dialog");
  await page.getByTestId("instance-add").click();
  await dialogOpen(page);
  await expectIconButton(page, page.getByTestId("instance-save"), "Save");
  await closeDialog(page);

  await page.getByTestId("instance-row-app").getByTestId("instance-delete").click();
  await dialogOpen(page);
  await expect(dialog).toContainText("Delete or revoke this item?");
  await expect(dialog).toContainText("This removes the selected item.");
  await expectIconButton(page, page.getByTestId("confirm-delete"), "Confirm");
  await closeDialog(page);

  await page.getByTestId("nav-tokens").click();
  await page.getByTestId("token-add").click();
  await dialogOpen(page);
  await page.getByTestId("token-name").fill("agent");
  await expectIconButton(page, page.getByTestId("token-save"), "Save");
  await page.getByTestId("token-save").click();
  await expect(page.getByTestId("token-secret")).toHaveText(secret);
  await expect(page.getByText("Copy now. This token is shown only once.")).toBeVisible();
});

test("signing in submits with an icon", async ({ page }) => {
  await open(page, { requireToken: true });
  const dialog = page.getByRole("dialog");
  await dialogOpen(page);
  await expect(dialog).toContainText("Sign in");
  // The field is named by its label alone, not also by the eye icon that
  // shows or hides what is typed.
  await expect(page.getByTestId("admin-token-input")).toHaveAccessibleName("Password");
  await page.getByTestId("admin-token-input").fill(adminPassword);
  await expectIconButton(page, page.getByTestId("admin-token-submit"), "Sign in");
  await page.getByTestId("admin-token-submit").click();
  await expect(page.getByTestId("instance-row-app")).toBeVisible();

  // Dismissing the prompt leaves a banner with a way back.
  await page.getByTestId("admin-sign-out").click();
  await expect(dialog).toBeVisible();
  await closeDialog(page);
  await expectIconButton(page, page.getByTestId("admin-sign-in"), "Sign in");
});

test("no button on any page or dialog is without a name", async ({ page }) => {
  await open(page);
  const check = async (where) =>
    expect(await namelessButtons(page), where).toEqual([]);
  await expect(page.getByTestId("instance-row-app")).toBeVisible();
  await check("instances");
  await page.getByTestId("instance-row-app").getByTestId("instance-browse").click();
  await expect(page.getByTestId("table-row-users")).toBeVisible();
  await check("schema listing");
  await page.getByTestId("instance-add").click();
  await expect(page.getByTestId("instance-id")).toBeVisible();
  await check("add instance");
  await closeDialog(page);
  await page.getByTestId("nav-tokens").click();
  await expect(page.getByTestId("token-row-reader")).toBeVisible();
  await check("tokens");
  await page.getByTestId("token-add").click();
  await expect(page.getByTestId("token-name")).toBeVisible();
  await check("create token");
  await page.getByTestId("token-name").fill("agent");
  await page.getByTestId("token-save").click();
  await expect(page.getByTestId("token-secret")).toBeVisible();
  await check("new token and its addresses");
  // Saving closed the form; its mask is gone before the header can be used.
  await expect(page.getByRole("dialog")).toBeHidden();
  await page.getByTestId("admin-change-password").click();
  await expect(page.getByTestId("admin-change-current")).toBeVisible();
  await check("change password");
});

// iconsIn counts the icons an element holds, apart from antd's own controls.
const iconsIn = (locator) => locator.locator(".anticon");

// choose picks a database type in the connection form.
async function chooseType(page, type) {
  await page.getByTestId("connection-type").click();
  await page.getByTitle(type, { exact: true }).click();
}

test("testing a connection is an icon button and its result has an icon", async ({
  page,
}) => {
  await open(page);
  await page.getByTestId("instance-add").click();
  await dialogOpen(page);
  await expectIconButton(page, page.getByTestId("connection-test"), "Test connection");
  await page.getByTestId("connection-test").click();
  const result = page.getByTestId("connection-test-result");
  await expect(result).toHaveText("Connected");
  await expect(iconsIn(result)).toHaveCount(1);
});

test("each input of a server connection has an icon and keeps its name", async ({
  page,
}) => {
  await open(page);
  await page.getByTestId("instance-add").click();
  await dialogOpen(page);
  await chooseType(page, "mysql");
  for (const [id, name] of [
    ["connection-host", "Host"],
    ["connection-port", "Port"],
    ["connection-user", "Username"],
    ["connection-password", "Password"],
    ["connection-database", "Database"],
    ["instance-dsn", "Connection string (paste here)"],
  ]) {
    const input = page.getByTestId(id);
    // The words stay, and the icon in front of the input does not change what
    // a screen reader calls it.
    await expect(input, `${name}: name`).toHaveAccessibleName(name);
    await expect(
      iconsIn(input.locator("xpath=ancestor::label[1]").locator(".ant-input-prefix")),
      `${name}: icon`,
    ).toHaveCount(1);
  }
});

test("SQLite storage and the advanced parameters have icons", async ({ page }) => {
  await open(page);
  await page.getByTestId("instance-add").click();
  await dialogOpen(page);
  await chooseType(page, "sqlite");
  const storage = page.getByTestId("connection-storage");
  for (const name of ["Memory", "File"]) {
    await expect(storage.getByRole("radio", { name, exact: true })).toBeAttached();
    await expect(iconsIn(storage.locator("label", { hasText: name })), name).toHaveCount(1);
  }
  await storage.getByText("File", { exact: true }).click();
  await expect(
    iconsIn(page.getByTestId("connection-path").locator("xpath=ancestor::label[1]").locator(".ant-input-prefix")),
  ).toHaveCount(1);
  const summary = page.locator("summary", { hasText: "Advanced parameters" });
  await expect(summary).toHaveText("Advanced parameters");
  await expect(iconsIn(summary)).toHaveCount(1);
});

test("the notices of the connection form carry an icon", async ({ page }) => {
  await open(page);
  const dialog = page.getByRole("dialog");
  await page.getByTestId("instance-add").click();
  await dialogOpen(page);
  await page.getByTestId("instance-dsn").fill("not a connection string");
  const problem = dialog.locator(".ant-alert-error");
  await expect(problem).toBeVisible();
  await expect(iconsIn(problem)).toHaveCount(1);
  await closeDialog(page);

  // A connection the server cannot show leaves only the name and notes.
  await page.getByTestId("instance-row-down").getByTestId("instance-edit").click();
  await dialogOpen(page);
  const hidden = dialog.getByTestId("connection-hidden");
  await expect(hidden).toBeVisible();
  await expect(iconsIn(hidden)).toHaveCount(1);
});
