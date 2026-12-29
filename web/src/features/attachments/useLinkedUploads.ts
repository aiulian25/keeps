import { useCallback, useEffect, useRef, useState } from "react";
import { itemsApi } from "../../api/endpoints";
import type { Attachment, Item } from "../../api/types";
import { useUploads } from "./useUploads";

/** Existing items commit each file immediately. A list retry must never repeat that write. */
export function useLinkedUploads(
  item: Item,
  reload: () => Promise<Item | null>,
) {
  const [stale, setStale] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const queue = useRef(Promise.resolve());

  // Concurrent uploads can finish in either order. Serialize their reads so
  // an older snapshot cannot replace a list that already showed both files.
  const refresh = useCallback(() => {
    queue.current = queue.current.then(async () => {
      setRefreshing(true);
      try {
        const next = await reload();
        setStale(next === null);
      } catch {
        setStale(true);
      } finally {
        setRefreshing(false);
      }
    });
  }, [reload]);

  const link = useCallback(
    async (attachment: Attachment) => {
      await itemsApi.linkAttachments(item.id, [attachment.id]);
      refresh();
      return "linked" as const;
    },
    [item.id, refresh],
  );

  const uploads = useUploads(link);
  const { uploads: rows, remove } = uploads;
  useEffect(() => {
    const attached = new Set(
      [...item.photos, ...item.documents].map((file) => file.id),
    );
    for (const row of rows) {
      if (
        row.status === "linked" &&
        row.attachment &&
        attached.has(row.attachment.id)
      ) {
        remove(row.key);
      }
    }
  }, [item, rows, remove]);

  return { ...uploads, link, stale, refreshing, refresh };
}
