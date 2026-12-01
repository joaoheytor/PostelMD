import { describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import { restoreTarget, Trash, type TrashDeps } from "./trash";
import type { TrashItem } from "./trash-api";

const note: TrashItem = { id: "20261110T143005.000000000Z", name: "runbook.md", kind: "file", deletedAt: "2026-11-10T14:30:05Z", size: 4 };
const folder: TrashItem = { id: "20261110T143006.000000000Z", name: "ops", kind: "folder", deletedAt: "2026-11-10T14:30:06Z" };

function deps(over: Partial<TrashDeps> = {}): TrashDeps {
  return {
    list: async () => ({ items: [folder, note], truncated: false }),
    restore: async (_id, f, n) => (f === "" ? n : `${f}/${n}`),
    purge: async () => {},
    empty: async () => ({ purged: 2, busy: 0 }),
    changed: vi.fn(async () => {}),
    reveal: vi.fn(async () => {}),
    ...over,
  };
}

describe("restoreTarget", () => {
  it.each([
    ["", "runbook.md", "file", { folder: "", name: "runbook.md" }],
    ["  ", "runbook.md", "file", { folder: "", name: "runbook.md" }],
    ["runbook.md", "runbook.md", "file", { folder: "", name: "runbook.md" }],
    ["ops/", "runbook.md", "file", { folder: "ops", name: "runbook.md" }],
    ["/ops/db/", "runbook.md", "file", { folder: "ops/db", name: "runbook.md" }],
    ["ops/old-runbook", "runbook.md", "file", { folder: "ops", name: "old-runbook.md" }],
    ["ops/notes.txt", "runbook.md", "file", { folder: "ops", name: "notes.txt" }],
    ["archive/ops", "ops", "folder", { folder: "archive", name: "ops" }],
  ] as const)("%j for %s (%s) is %j", (typed, name, kind, want) => {
    expect(restoreTarget(typed, name, kind)).toEqual(want);
  });
});

describe("Trash", () => {
  it("lists the items", async () => {
    const t = new Trash(deps());
    await t.load();
    expect(t.state.value.items?.map((i) => i.name)).toEqual(["ops", "runbook.md"]);
    expect(t.state.value.error).toBeUndefined();
  });

  it("says why it couldn't list", async () => {
    const t = new Trash(deps({ list: () => Promise.reject(new ApiError(500, "the server had an error; its log says more")) }));
    await t.load();
    expect(t.state.value.error).toBe("Couldn't list the trash: the server had an error; its log says more");
  });

  it("restores where asked, drops the item from the list and shows it in the tree", async () => {
    const d = deps();
    const restore = vi.spyOn(d, "restore");
    const t = new Trash(d);
    await t.load();
    expect(await t.restore(note, "ops/")).toBe("ops/runbook.md");
    expect(restore).toHaveBeenCalledWith(note.id, "ops", "runbook.md");
    expect(t.state.value.items).toEqual([folder]);
    expect(d.changed).toHaveBeenCalledWith("ops/runbook.md");
    expect(d.reveal).toHaveBeenCalledWith("ops/runbook.md");
  });

  it("refuses a note restored under a name starting with a dot, as New note and Rename do", async () => {
    const d = deps();
    const restore = vi.spyOn(d, "restore");
    const t = new Trash(d);
    await t.load();
    expect(await t.restore(note, ".hidden")).toBeUndefined();
    expect(restore).not.toHaveBeenCalled();
    expect(t.state.value.error).toMatch(/^Couldn't restore runbook\.md: A note name can't start with a dot/);
    expect(t.state.value.items).toHaveLength(2);
    // A dot folder is fine, and so is a folder restored as a dot name: only note names count.
    expect(await t.restore(note, ".github/pr-checklist")).toBe(".github/pr-checklist.md");
    expect(await t.restore(folder, ".config")).toBe(".config");
  });

  it("explains a name clash plainly and keeps the item", async () => {
    const d = deps();
    vi.spyOn(d, "restore").mockRejectedValueOnce(new ApiError(409, "something with that name is already there; choose another name"));
    const t = new Trash(d);
    await t.load();
    expect(await t.restore(note, "")).toBeUndefined();
    expect(t.state.value.error).toBe("Couldn't restore runbook.md: the vault already has something named runbook.md. Type another name.");
    expect(t.state.value.items).toHaveLength(2);
    expect(await t.restore(folder, "archive/")).toBe("archive/ops");
    expect(t.state.value.error).toBeUndefined(); // a later restore clears it
  });

  // A 409 with the code trash-busy is not a name clash: another tab or the purge is moving the
  // item (ADR-0048), so another name wouldn't help.
  it("tells an item busy elsewhere from a name clash", async () => {
    const busy = new ApiError(409, "that item is still being moved to the trash, or out of it; it can't be restored now", 0, "trash-busy");
    const t = new Trash(deps({ restore: () => Promise.reject(busy) }));
    await t.load();
    expect(await t.restore(note, "ops/")).toBeUndefined();
    expect(t.state.value.error).toBe(
      "Couldn't restore runbook.md: it's being moved into or out of the trash right now. If it's still listed in a moment, try again.",
    );
  });

  // Busy, then gone when the list is read again (restored elsewhere, or purged): a retry
  // wouldn't help, so the alert doesn't suggest one (#216).
  it("says an item busy elsewhere that has left the trash is no longer there", async () => {
    const busy = new ApiError(409, "busy", 0, "trash-busy");
    const list = vi.fn(async () => ({ items: [folder, note], truncated: false }));
    const t = new Trash(deps({ list, restore: () => Promise.reject(busy) }));
    await t.load();
    list.mockResolvedValueOnce({ items: [folder], truncated: false });
    expect(await t.restore(note, "ops/")).toBeUndefined();
    expect(t.state.value.error).toBe("Couldn't restore runbook.md: it's no longer in the trash.");
  });

  // A retry clears the last error before its request, so the same message again is a new
  // alert a screen reader announces, not an unchanged node.
  it("clears the error while a retry is in flight", async () => {
    const busy = new ApiError(409, "busy", 0, "trash-busy");
    const seen: (string | undefined)[] = [];
    const t: Trash = new Trash(
      deps({
        restore: () => {
          seen.push(t.state.value.error);
          return Promise.reject(busy);
        },
      }),
    );
    await t.load();
    await t.restore(note, "ops/");
    await t.restore(note, "ops/");
    expect(t.state.value.error).toMatch(/^Couldn't restore runbook\.md: it's being moved/);
    expect(seen).toEqual([undefined, undefined]);
  });

  // After any failure the list is read again: the item may be gone (410), or restored even
  // though the answer was an error (a sync failed after the rename; ADR-0024).
  it.each([
    [410, "that item is no longer in the trash"],
    [500, "the server had an error; its log says more"],
    [404, "that folder doesn't exist"],
  ])("reloads the list after a %i", async (status, why) => {
    const list = vi.fn(async () => ({ items: [folder, note], truncated: false }));
    const t = new Trash(deps({ list, restore: () => Promise.reject(new ApiError(status, why)) }));
    await t.load();
    list.mockResolvedValueOnce({ items: [folder], truncated: false });
    expect(await t.restore(note, "")).toBeUndefined();
    expect(list).toHaveBeenCalledTimes(2);
    expect(t.state.value.items).toEqual([folder]);
    expect(t.state.value.error).toBe(`Couldn't restore runbook.md: ${why}`);
  });
});
