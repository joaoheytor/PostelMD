import { existsSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { env, expect, login, noSeriousA11yViolations, test } from "./helpers";

// Deleting from the trash for good (ADR-0049): one item or all of them, each asked first in
// the dialog. Removal is checked on disk, in the trash folder. Logs in with the password
// 01-workspace.spec.ts sets: run it with the whole suite (make e2e).

const vault = (...p: string[]) => join(env("PM_E2E_VAULT"), ...p);
const trashDir = () => vault(".postelmd-trash");

/** The trash entry (its stamp folder) that holds name, or "" when there is none. */
function entryOf(name: string): string {
  const stamp = existsSync(trashDir()) ? readdirSync(trashDir()).find((d) => existsSync(join(trashDir(), d, name))) : undefined;
  return stamp === undefined ? "" : join(trashDir(), stamp);
}

async function deleteNote(page: Page, name: string): Promise<void> {
  await page.getByRole("button", { name, exact: true }).click();
  page.once("dialog", (d) => void d.accept());
  await page.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(page.getByRole("button", { name, exact: true })).toHaveCount(0);
}

async function openTrash(page: Page) {
  await page.getByRole("button", { name: "Trash", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Trash" });
  await expect(dialog.getByRole("list", { name: "Deleted items" })).toBeVisible();
  return dialog;
}

/** Creates the notes, logs in and deletes them in order: the last one is listed first. */
async function trashed(page: Page, ...names: string[]): Promise<void> {
  for (const n of names) writeFileSync(vault(n), `# ${n}\n`);
  await login(page);
  for (const n of names) await deleteNote(page, n);
}

test("Delete forever asks first, and removes the item for good", async ({ page }) => {
  await trashed(page, "keep-me.md", "purge-me.md");
  const entry = entryOf("purge-me.md");
  expect(entry).not.toBe("");
  const dialog = await openTrash(page);
  const item = dialog.getByRole("listitem").filter({ hasText: "purge-me.md" });
  // Just deleted: the purge takes it in 7 days, and the list never says sooner.
  await expect(item).toContainText("removed for good in 6 days");

  // The confirmation is in the dialog, with the focus on Cancel; Escape and Cancel close it,
  // not the dialog, and give the focus back to the button.
  const del = dialog.getByRole("button", { name: "Delete forever: purge-me.md" });
  const confirm = dialog.getByRole("group", { name: "Delete purge-me.md forever? This can't be undone." });
  await del.click();
  await expect(confirm.getByRole("button", { name: "Cancel" })).toBeFocused();
  await noSeriousA11yViolations(page);
  await page.keyboard.press("Escape");
  await expect(confirm).toHaveCount(0);
  await expect(dialog).toBeVisible();
  await expect(del).toBeFocused();
  await page.keyboard.press("Enter");
  await confirm.getByRole("button", { name: "Cancel" }).click();
  await expect(del).toBeFocused();
  expect(existsSync(entry)).toBe(true);

  await del.click();
  await confirm.getByRole("button", { name: "Delete forever" }).click();
  await expect.poll(() => existsSync(entry)).toBe(false);
  await expect(item).toHaveCount(0);
  await expect(dialog.getByRole("status")).toHaveText("Deleted purge-me.md forever.");
  // The focus goes to the next item's Restore button, not to the page.
  await expect(dialog.getByRole("button", { name: "Restore keep-me.md" })).toBeFocused();
  expect(existsSync(entryOf("keep-me.md"))).toBe(true);
});

// The rare answers last only while something else holds the item (409) or until a restart
// after a storage error (503), so they are replayed here, as internal/http writes them.
test("Delete forever on a busy item or a read-only server keeps it and says why", async ({ page }) => {
  await trashed(page, "held.md");
  const entry = entryOf("held.md");
  const answers = [
    { status: 409, body: { code: "trash-busy", error: "that item is still being moved to the trash, or out of it; it can't be deleted now" } },
    {
      status: 503,
      body: { code: "read-only", error: "the server is read-only after a storage error; reading works, changes wait until an administrator fixes it and restarts the server" },
    },
  ];
  await page.route("**/api/v1/trash/*", (route) => {
    const a = route.request().method() === "DELETE" ? answers.shift() : undefined;
    return a ? route.fulfill({ status: a.status, contentType: "application/json", body: JSON.stringify(a.body) }) : route.fallback();
  });
  const dialog = await openTrash(page);
  const del = dialog.getByRole("button", { name: "Delete forever: held.md" });
  const confirm = dialog.getByRole("group", { name: "Delete held.md forever? This can't be undone." });

  await del.click();
  await confirm.getByRole("button", { name: "Delete forever" }).click();
  await expect(dialog.getByRole("alert")).toHaveText(
    "Couldn't delete held.md forever: it's being moved into or out of the trash right now. If it's still listed in a moment, try again.",
  );
  await expect(del).toBeFocused(); // still listed: the focus goes back to its button

  await page.keyboard.press("Enter");
  await confirm.getByRole("button", { name: "Delete forever" }).click();
  await expect(dialog.getByRole("alert")).toHaveText(
    "Couldn't delete held.md forever: the server is read-only after a storage error. Nothing can be deleted until an administrator fixes it and restarts the server.",
  );
  await expect(del).toBeFocused();
  expect(existsSync(entry)).toBe(true);
  await expect(dialog.getByRole("listitem").filter({ hasText: "held.md" })).toBeVisible();
});

test("Empty trash names how many items go, says which were busy, and empties it", async ({ page }) => {
  await trashed(page, "empty-a.md", "empty-b.md");
  const entries = [entryOf("empty-a.md"), entryOf("empty-b.md")];
  const dialog = await openTrash(page);
  // Earlier tests leave items in the trash: the question names as many as are listed.
  const n = await dialog.getByRole("list", { name: "Deleted items" }).getByRole("listitem").count();
  expect(n).toBeGreaterThan(1);
  // Used only while the confirmation, whose button has the same name, is closed.
  const empty = dialog.getByRole("button", { name: "Empty trash" });
  const confirm = dialog.getByRole("group", { name: `Delete all ${n} items in the trash forever? This can't be undone.` });

  await empty.click();
  await expect(confirm.getByRole("button", { name: "Cancel" })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(empty).toBeFocused();
  expect(entries.every((e) => existsSync(e))).toBe(true);

  // Items something else was moving stay, and the alert says how many.
  let replay = true;
  await page.route("**/api/v1/trash", (route) => {
    if (route.request().method() !== "DELETE" || !replay) return route.fallback();
    replay = false;
    return route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ purged: 0, busy: 2 }) });
  });
  await empty.click();
  await confirm.getByRole("button", { name: "Empty trash" }).click();
  await expect(dialog.getByRole("alert")).toHaveText(
    "2 items were being moved into or out of the trash, so they weren't deleted. If they're still listed in a moment, try again.",
  );
  await expect(dialog.getByRole("listitem").filter({ hasText: "empty-a.md" })).toBeVisible();
  await expect(empty).toBeFocused();

  await empty.click();
  await confirm.getByRole("button", { name: "Empty trash" }).click();
  await expect.poll(() => entries.filter((e) => existsSync(e)).length).toBe(0);
  await expect(dialog.getByText("The trash is empty.")).toBeVisible();
  await expect(dialog.getByRole("alert")).toHaveCount(0);
  await expect(dialog.getByRole("status")).toHaveText(/^Deleted \d+ items forever\.$/);
  await expect(dialog.getByRole("button", { name: "Close" })).toBeFocused();
  await expect(empty).toHaveCount(0);
});

// #216: a restore that fails because the item left the trash meanwhile closes its form, and
// the focus goes to the next item, not to the page.
test("a restore whose item left the trash meanwhile says so and keeps the focus in the dialog", async ({ page }) => {
  await trashed(page, "stays.md", "goes.md");
  const dialog = await openTrash(page);
  await dialog.getByRole("button", { name: "Restore goes.md" }).click();
  await expect(dialog.getByLabel("Restore goes.md to")).toBeFocused();
  // Another tab deletes it forever while the form is open.
  const gone = await page.evaluate(async () => {
    const { items } = (await (await fetch("/api/v1/trash")).json()) as { items: { id: string; name: string }[] };
    const id = items.find((i) => i.name === "goes.md")?.id ?? "";
    return (await fetch(`/api/v1/trash/${encodeURIComponent(id)}`, { method: "DELETE" })).status;
  });
  expect(gone).toBe(204);

  await page.keyboard.press("Enter");
  await expect(dialog.getByRole("alert")).toHaveText("Couldn't restore goes.md: that item is no longer in the trash");
  await expect(dialog.getByLabel("Restore goes.md to")).toHaveCount(0);
  await expect(dialog.getByRole("button", { name: "Restore stays.md" })).toBeFocused();
  expect(existsSync(vault("goes.md"))).toBe(false);
});
