import { describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import { canPurge, emptyQuestion, removesIn, Trash, type TrashDeps } from "./trash";
import type { TrashItem } from "./trash-api";

// Deleting from the trash for good (ADR-0049), and when the purge does it by itself.

const note: TrashItem = {
  id: "20261110T143005.000000000Z",
  name: "runbook.md",
  kind: "file",
  deletedAt: "2026-11-10T14:30:05Z",
  size: 4,
  removesAt: "2026-11-17T14:30:05Z",
};
const folder: TrashItem = { id: "20261110T143006.000000000Z", name: "ops", kind: "folder", deletedAt: "2026-11-10T14:30:06Z", removesAt: "2026-11-17T14:30:06Z" };

const busy = () => new ApiError(409, "that item is still being moved to the trash, or out of it; it can't be deleted now", 0, "trash-busy");
// As api.ts words every 503, whatever the server said; only the code tells them apart.
const readOnly = () => new ApiError(503, "the server is busy; try again in a moment", 0, "read-only");

function deps(over: Partial<TrashDeps> = {}): TrashDeps {
  return {
    list: vi.fn(async () => ({ items: [folder, note], truncated: false })),
    restore: async () => "",
    purge: vi.fn(async () => {}),
    empty: vi.fn(async () => ({ purged: 2, busy: 0 })),
    changed: async () => {},
    reveal: async () => {},
    ...over,
  };
}

async function loaded(d: TrashDeps): Promise<Trash> {
  const t = new Trash(d);
  await t.load();
  return t;
}

const hour = 3_600_000;
const day = 24 * hour;

describe("removesIn", () => {
  const at = Date.parse("2026-11-17T14:30:05Z"); // note's removesAt
  it.each([
    [7 * day - 1, "removed for good in 6 days"], // just deleted: it never says sooner than it is
    [3 * day, "removed for good in 3 days"],
    [2 * day, "removed for good in 2 days"],
    [2 * day - 1, "removed for good in 47 hours"],
    [hour, "removed for good in 1 hour"],
    [hour - 1, "removed for good within the hour"],
    [-day, "removed for good within the hour"], // past: the purge takes it within the hour
  ])("%i ms before removesAt says %j", (left, want) => {
    expect(removesIn(note.removesAt, at - left)).toBe(want);
  });

  it("says nothing without a removesAt or with one it can't read", () => {
    expect(removesIn(undefined, at)).toBe("");
    expect(removesIn("soon", at)).toBe("");
  });
});

describe("canPurge and emptyQuestion", () => {
  it("offers deleting forever only for a trash whose list says when items go", () => {
    expect(canPurge([folder, note])).toBe(true);
    const mvp: TrashItem = { id: note.id, name: note.name, kind: note.kind, deletedAt: note.deletedAt };
    expect(canPurge([mvp])).toBe(false);
    expect(canPurge([])).toBe(false);
    expect(canPurge(undefined)).toBe(false);
  });

  it("names how many items go, and never the listed count as all when there are more", () => {
    expect(emptyQuestion(1, false)).toBe("Delete the 1 item in the trash forever? This can't be undone.");
    expect(emptyQuestion(3, false)).toBe("Delete all 3 items in the trash forever? This can't be undone.");
    expect(emptyQuestion(1000, true)).toBe("Delete all the items in the trash, more than the 1000 listed, forever? This can't be undone.");
  });
});

describe("Trash.purge", () => {
  it("deletes an item forever (204), drops it from the list and says so", async () => {
    const d = deps();
    const t = await loaded(d);
    expect(await t.purge(note)).toBe(true);
    expect(d.purge).toHaveBeenCalledWith(note.id);
    expect(t.state.value.items).toEqual([folder]);
    expect(t.state.value.status).toBe("Deleted runbook.md forever.");
    expect(t.state.value.error).toBeUndefined();
    expect(d.list).toHaveBeenCalledTimes(1);
  });

  // After any failure the list is read again, as after a restore's.
  it.each([
    ["a 410", new ApiError(410, "that item is no longer in the trash"), [folder], "that item is no longer in the trash"],
    ["a 409 trash-busy, still listed", busy(), [folder, note], "it's being moved into or out of the trash right now. If it's still listed in a moment, try again."],
    ["a 409 trash-busy, gone meanwhile", busy(), [folder], "it's no longer in the trash."],
    [
      "a 503 read-only",
      readOnly(),
      [folder, note],
      "the server is read-only after a storage error. Nothing can be deleted until an administrator fixes it and restarts the server.",
    ],
    ["a 503 without the code", new ApiError(503, "the server is busy; try again in a moment"), [folder, note], "the server is busy; try again in a moment"],
    ["a 500", new ApiError(500, "the server had an error; its log says more"), [folder, note], "the server had an error; its log says more"],
  ])("after %s it reads the list again and says why", async (_, err, after, why) => {
    const d = deps({ purge: () => Promise.reject(err) });
    const t = await loaded(d);
    vi.mocked(d.list).mockResolvedValueOnce({ items: after, truncated: false });
    expect(await t.purge(note)).toBe(false);
    expect(d.list).toHaveBeenCalledTimes(2);
    expect(t.state.value.items).toEqual(after);
    expect(t.state.value.error).toBe(`Couldn't delete runbook.md forever: ${why}`);
    expect(t.state.value.status).toBeUndefined();
  });

  // The same message after a retry is a new alert a screen reader announces again.
  it("clears the error and the status before each request", async () => {
    const seen: [string | undefined, string | undefined][] = [];
    const t: Trash = await loaded(
      deps({
        purge: () => {
          seen.push([t.state.value.error, t.state.value.status]);
          return seen.length === 1 ? Promise.resolve() : Promise.reject(busy());
        },
      }),
    );
    await t.purge(folder);
    await t.purge(note);
    await t.purge(note);
    expect(seen).toEqual([
      [undefined, undefined],
      [undefined, undefined],
      [undefined, undefined],
    ]);
    expect(t.state.value.error).toMatch(/^Couldn't delete runbook\.md forever: it's being moved/);
  });
});

describe("Trash.empty", () => {
  it("empties the trash, reads the list again and says how many went", async () => {
    const d = deps();
    const t = await loaded(d);
    vi.mocked(d.list).mockResolvedValueOnce({ items: [], truncated: false });
    await t.empty();
    expect(d.empty).toHaveBeenCalledOnce();
    expect(d.list).toHaveBeenCalledTimes(2);
    expect(t.state.value.items).toEqual([]);
    expect(t.state.value.status).toBe("Deleted 2 items forever.");
    expect(t.state.value.error).toBeUndefined();
  });

  it.each([
    [1, "1 item was being moved into or out of the trash, so it wasn't deleted. If it's still listed in a moment, try again."],
    [2, "2 items were being moved into or out of the trash, so they weren't deleted. If they're still listed in a moment, try again."],
  ])("says how many items something else was moving (%i), which stay listed", async (n, want) => {
    const d = deps({ empty: async () => ({ purged: 1, busy: n }) });
    const t = await loaded(d);
    vi.mocked(d.list).mockResolvedValueOnce({ items: [note], truncated: false });
    await t.empty();
    expect(t.state.value.items).toEqual([note]);
    expect(t.state.value.status).toBe("Deleted 1 item forever.");
    expect(t.state.value.error).toBe(want);
  });

  it.each([
    ["a 409 trash-busy", busy(), "it's being moved into or out of the trash right now. If it's still listed in a moment, try again."],
    ["a 503 read-only", readOnly(), "the server is read-only after a storage error. Nothing can be deleted until an administrator fixes it and restarts the server."],
    ["a 500 part way", new ApiError(500, "the server had an error; its log says more"), "the server had an error; its log says more"],
  ])("after %s it reads the list again and says why", async (_, err, why) => {
    const d = deps({ empty: () => Promise.reject(err) });
    const t = await loaded(d);
    vi.mocked(d.list).mockResolvedValueOnce({ items: [note], truncated: false });
    await t.empty();
    expect(d.list).toHaveBeenCalledTimes(2);
    expect(t.state.value.items).toEqual([note]);
    expect(t.state.value.error).toBe(`Couldn't empty the trash: ${why}`);
    expect(t.state.value.status).toBeUndefined();
  });

  it("clears the last error and status before its request", async () => {
    const seen: [string | undefined, string | undefined][] = [];
    const t: Trash = await loaded(
      deps({
        empty: () => {
          seen.push([t.state.value.error, t.state.value.status]);
          return Promise.resolve({ purged: 0, busy: 1 });
        },
      }),
    );
    await t.empty();
    await t.empty();
    expect(seen).toEqual([
      [undefined, undefined],
      [undefined, undefined],
    ]);
  });
});
