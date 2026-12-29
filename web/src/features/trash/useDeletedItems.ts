import { useEffect, useState } from "react";
import { itemsApi } from "../../api/endpoints";
import type { ItemSummary } from "../../api/types";
import { PAGE_SIZE } from "../../constants/limits";
import { errorMessage } from "../account/errors";

interface PageRequest {
  pages: number;
  // Only an append can reuse a cursor. A mutation shifts every later page.
  cursor?: string;
}

interface DeletedList {
  items: ItemSummary[] | null;
  request: PageRequest;
  nextCursor?: string;
  loading: boolean;
  loadError: string;
}

async function readPages(request: PageRequest, signal: AbortSignal) {
  const items: ItemSummary[] = [];
  let cursor = request.cursor;
  const limit = cursor ? 1 : request.pages;
  for (let index = 0; index < limit; index++) {
    const page = await itemsApi.list(
      { deleted: true, limit: PAGE_SIZE, cursor },
      signal,
    );
    signal.throwIfAborted();
    items.push(...page.items);
    cursor = page.nextCursor;
    if (!cursor) break;
  }
  return { items, nextCursor: cursor };
}

export function useDeletedItems() {
  const [list, setList] = useState<DeletedList>({
    items: null,
    request: { pages: 1 },
    loading: true,
    loadError: "",
  });
  const { request } = list;

  useEffect(() => {
    const controller = new AbortController();
    readPages(request, controller.signal).then(
      ({ items, nextCursor }) => {
        if (controller.signal.aborted) return;
        setList((current) =>
          current.request !== request
            ? current
            : {
                ...current,
                items: request.cursor
                  ? [...(current.items ?? []), ...items]
                  : items,
                nextCursor,
                loading: false,
              },
        );
      },
      (caught) => {
        if (controller.signal.aborted) return;
        setList((current) =>
          current.request !== request
            ? current
            : {
                ...current,
                loading: false,
                loadError: errorMessage(caught),
              },
        );
      },
    );
    return () => controller.abort();
  }, [request]);

  // Retain the visible rows while rebuilding the requested window. A second
  // committed change supersedes even an unfinished append or refresh.
  const drop = (id: number) =>
    setList((current) => ({
      items: current.items?.filter((item) => item.id !== id) ?? null,
      request: { pages: current.request.pages },
      loading: true,
      loadError: "",
    }));

  return {
    items: list.items,
    loading: list.loading,
    loadError: list.loadError,
    hasMore: Boolean(list.nextCursor),
    loadMore: () =>
      setList((current) => {
        if (current.loading || !current.nextCursor) return current;
        return {
          ...current,
          loading: true,
          request: {
            pages: current.request.pages + 1,
            cursor: current.nextCursor,
          },
        };
      }),
    retry: () =>
      setList((current) => ({
        ...current,
        loading: true,
        loadError: "",
        request: { ...current.request },
      })),
    restore: async (id: number) => {
      await itemsApi.restore(id);
      drop(id);
    },
    purge: async (id: number) => {
      await itemsApi.purge(id);
      drop(id);
    },
  };
}
