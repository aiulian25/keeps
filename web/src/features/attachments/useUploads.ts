import { useCallback, useEffect, useRef, useState } from "react";
import { ApiError, STATUS_NOT_FOUND } from "../../api/client";
import { attachmentsApi } from "../../api/endpoints";
import type { Attachment, AttachmentKind } from "../../api/types";
import { MAXIMUM_UPLOAD_BYTES } from "../../constants/limits";
import { UPLOAD_COPY } from "./copy";

export interface Upload {
  key: string;
  file: File;
  kind: AttachmentKind;
  progress: number;
  /** "done" stays staged for a form. "linked" is committed and awaiting the item list. */
  status:
    | "uploading"
    | "linking"
    | "linked"
    | "done"
    | "failed"
    | "linkFailed"
    | "checking"
    | "checkFailed"
    | "unavailable";
  error?: string;
  attachment?: Attachment;
}

function failureMessage(error: unknown, fallback: string) {
  return error instanceof ApiError ? error.message : fallback;
}

/** A file that finished uploading before a refresh: only its record is left. */
function restoredUpload(attachment: Attachment): Upload {
  return {
    key: crypto.randomUUID(),
    file: new File([], attachment.filename),
    kind: attachment.kind,
    progress: 1,
    status: attachment.token ? "checking" : "unavailable",
    error: attachment.token ? undefined : UPLOAD_COPY.unavailable,
    attachment,
  };
}

async function checkAttachment(
  original: Attachment,
  signal?: AbortSignal,
): Promise<Partial<Upload>> {
  try {
    const current = await attachmentsApi.metadata(original.id, signal);
    if (
      current.id === original.id &&
      current.kind === original.kind &&
      current.token === original.token
    ) {
      return {
        status: "done",
        attachment: current,
        file: new File([], current.filename),
        error: undefined,
      };
    }
  } catch (error) {
    if (!(error instanceof ApiError && error.status === STATUS_NOT_FOUND)) {
      return { status: "checkFailed", error: UPLOAD_COPY.checkFailed };
    }
  }
  // Keep the original row removable. Never adopt a replacement's token.
  return { status: "unavailable", error: UPLOAD_COPY.unavailable };
}

/**
 * Uploads files as soon as they are chosen, independently of saving the item,
 * so a failed upload never loses the typed details and can be retried alone.
 * When `onUploaded` adds the file to an item, the upload is done only once
 * that has worked too; if it fails, Retry adds the same uploaded file again
 * instead of uploading it a second time. A carried or restored file must
 * still match its saved token before we show its preview or allow saving.
 */
export function useUploads(
  onUploaded?: (attachment: Attachment) => unknown,
  restored: Attachment[] = [],
) {
  const [initial] = useState(() => restored.map(restoredUpload));
  const [uploads, setUploads] = useState<Upload[]>(initial);
  const controllers = useRef(new Map<string, AbortController>());

  const update = useCallback(
    (key: string, change: Partial<Upload>) =>
      setUploads((current) =>
        current.map((upload) =>
          upload.key === key ? { ...upload, ...change } : upload,
        ),
      ),
    [],
  );

  const check = useCallback(
    (upload: Upload, signal?: AbortSignal) => {
      const original = upload.attachment;
      if (!original?.token) return;
      checkAttachment(original, signal).then((change) => {
        if (!signal?.aborted) update(upload.key, change);
      });
    },
    [update],
  );

  useEffect(() => {
    const controller = new AbortController();
    for (const upload of initial) {
      if (upload.status === "checking") check(upload, controller.signal);
    }
    return () => controller.abort();
  }, [initial, check]);

  const recheck = useCallback(
    (upload: Upload) => {
      update(upload.key, { status: "checking", error: undefined });
      check(upload);
    },
    [check, update],
  );

  /** Adds an uploaded file to its item, if there is one, before calling it done. */
  const finish = useCallback(
    (key: string, attachment: Attachment) => {
      if (!onUploaded) {
        update(key, { status: "done" });
        return Promise.resolve();
      }
      update(key, { status: "linking", error: undefined });
      return Promise.resolve(onUploaded(attachment))
        .then((result) =>
          update(key, { status: result === "linked" ? "linked" : "done" }),
        )
        .catch((error: unknown) =>
          update(key, {
            status: "linkFailed",
            error: failureMessage(error, UPLOAD_COPY.linkFailed),
          }),
        );
    },
    [onUploaded, update],
  );

  const start = useCallback(
    (file: File, kind: AttachmentKind, key: string = crypto.randomUUID()) => {
      if (file.size > MAXIMUM_UPLOAD_BYTES) {
        setUploads((current) => [
          ...current.filter((upload) => upload.key !== key),
          {
            key,
            file,
            kind,
            progress: 0,
            status: "failed",
            error: UPLOAD_COPY.tooLarge,
          },
        ]);
        return;
      }
      const controller = new AbortController();
      controllers.current.set(key, controller);
      setUploads((current) => [
        ...current.filter((upload) => upload.key !== key),
        { key, file, kind, progress: 0, status: "uploading" },
      ]);
      attachmentsApi
        .upload(
          kind,
          file,
          (progress) => update(key, { progress }),
          controller.signal,
        )
        .then((attachment) => {
          if (controller.signal.aborted) return;
          if (!onUploaded && !attachment.token) {
            update(key, { status: "failed", error: UPLOAD_COPY.failed });
            return;
          }
          update(key, { progress: 1, attachment });
          return finish(key, attachment);
        })
        .catch((error: unknown) => {
          const cancelled =
            error instanceof DOMException && error.name === "AbortError";
          if (cancelled) {
            setUploads((current) =>
              current.filter((upload) => upload.key !== key),
            );
            return;
          }
          update(key, {
            status: "failed",
            error: failureMessage(error, UPLOAD_COPY.failed),
          });
        })
        .finally(() => controllers.current.delete(key));
    },
    [finish, onUploaded, update],
  );

  const add = useCallback(
    (files: FileList | File[], kind: AttachmentKind) =>
      Array.from(files).forEach((file) => start(file, kind)),
    [start],
  );
  const retry = useCallback(
    (upload: Upload) => {
      if (upload.status === "checkFailed") {
        recheck(upload);
        return;
      }
      if (upload.status === "linkFailed" && upload.attachment) {
        finish(upload.key, upload.attachment);
        return;
      }
      start(upload.file, upload.kind, upload.key);
    },
    [start, finish, recheck],
  );
  const remove = useCallback((key: string) => {
    controllers.current.get(key)?.abort();
    setUploads((current) => current.filter((upload) => upload.key !== key));
  }, []);
  const clear = useCallback(() => setUploads([]), []);

  const completed = uploads.flatMap((upload) =>
    upload.status === "done" && upload.attachment ? [upload.attachment] : [],
  );
  const busy = uploads.some(
    (upload) =>
      upload.status === "uploading" ||
      upload.status === "linking" ||
      upload.status === "checking",
  );
  const ready = completed.length === uploads.length;
  const checkCompleted = () => {
    for (const upload of uploads) {
      if (upload.status === "done") recheck(upload);
    }
  };
  return {
    uploads,
    add,
    retry,
    remove,
    clear,
    completed,
    busy,
    ready,
    checkCompleted,
  };
}
