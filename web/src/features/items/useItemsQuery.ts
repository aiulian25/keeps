import { useCallback, useEffect, useState, useSyncExternalStore } from "react";
import type { ItemQuery } from "../../api/endpoints";
import { itemsApi } from "../../api/endpoints";
import type { ItemSummary } from "../../api/types";

// An Undo toast can outlive the page that created it. Notify whichever
// list is mounted now, including its room totals and navigation.
let version = 0;
const listeners = new Set<() => void>();
function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
function currentVersion() {
  return version;
}
function reload() {
  version++;
  for (const listener of listeners) listener();
}

interface Result {
  key: string;
  items: ItemSummary[];
  total: number;
  nextCursor?: string;
  failed: boolean;
}

function isAbort(error: unknown) {
  return error instanceof DOMException && error.name === "AbortError";
}

/**
 * Fetches one query (pass a stable/memoised object). A newer query aborts the
 * request still in flight, so slow responses never overwrite fresh ones.
 */
export function useItemsQuery(query: ItemQuery) {
  const [result, setResult] = useState<Result | null>(null);
  const reloadCount = useSyncExternalStore(subscribe, currentVersion);
  const [loadingMore, setLoadingMore] = useState(false);
  const key = `${JSON.stringify(query)}#${reloadCount}`;

  useEffect(() => {
    const controller = new AbortController();
    itemsApi
      .list(query, controller.signal)
      .then((page) => {
        if (controller.signal.aborted) return;
        setResult({
          key,
          items: page.items,
          total: page.total,
          nextCursor: page.nextCursor,
          failed: false,
        });
      })
      .catch((error: unknown) => {
        if (controller.signal.aborted || isAbort(error)) {
          return;
        }
        setResult({ key, items: [], total: 0, failed: true });
      });
    return () => controller.abort();
  }, [query, key]);

  const current = result?.key === key ? result : null;

  /** Rejects when the next page can't be loaded; the items already shown stay. */
  const loadMore = useCallback(async () => {
    if (!current?.nextCursor) {
      return;
    }
    setLoadingMore(true);
    try {
      const page = await itemsApi.list({
        ...query,
        cursor: current.nextCursor,
      });
      setResult((previous) => {
        if (previous?.key !== key) {
          return previous;
        }
        return {
          ...previous,
          items: [...previous.items, ...page.items],
          nextCursor: page.nextCursor,
        };
      });
    } finally {
      setLoadingMore(false);
    }
  }, [current, query, key]);

  return {
    items: current?.items ?? [],
    total: current?.total ?? 0,
    hasMore: Boolean(current?.nextCursor),
    loading: current === null,
    failed: current?.failed ?? false,
    loadingMore,
    loadMore,
    version: reloadCount,
    reload,
  };
}
