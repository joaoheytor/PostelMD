/** The trash API (ADR-0024), beside api.ts. */
import { json, ok, request } from "./api";

export interface TrashItem {
  /** The item's entry in the trash: what a restore names it by. Opaque to the app. */
  id: string;
  /** The item's name before the delete. */
  name: string;
  kind: "file" | "folder";
  /** When it was deleted (RFC 3339). */
  deletedAt: string;
  /** Files only. */
  size?: number;
  /**
   * When the purge removes it for good (RFC 3339; it goes within the hour after). Only a vault
   * whose trash has records sends it (ADR-0033), and only that vault can be purged (ADR-0049).
   */
  removesAt?: string;
}

/** The newest items in the trash; truncated when there are more than the server lists. */
export async function listTrash(): Promise<{ items: TrashItem[]; truncated: boolean }> {
  return (await (await ok(await request("GET", "/api/v1/trash"))).json()) as { items: TrashItem[]; truncated: boolean };
}

/**
 * Moves a trashed item back into folder ("" for the vault root), under name ("" keeps its
 * own); returns its new path. Fails with 409 if something there has that name: it never
 * overwrites.
 */
export async function restoreTrashed(id: string, folder: string, name: string): Promise<string> {
  const resp = await ok(await request("POST", `/api/v1/trash/${encodeURIComponent(id)}/restore`, json({ folder, name })));
  return ((await resp.json()) as { path: string }).path;
}

/**
 * Removes a trashed item for good (ADR-0049). Fails with 410 when it is no longer in the trash,
 * 409 trash-busy while something else is moving it.
 */
export async function purgeTrashed(id: string): Promise<void> {
  await ok(await request("DELETE", `/api/v1/trash/${encodeURIComponent(id)}`));
}

/** Removes every item in the trash for good: how many went, and how many something else was moving. */
export async function emptyTrash(): Promise<{ purged: number; busy: number }> {
  return (await (await ok(await request("DELETE", "/api/v1/trash"))).json()) as { purged: number; busy: number };
}
