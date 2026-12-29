import { useRef, useState, type DragEvent, type ReactNode } from "react";
import { RotateCcw, Star, X } from "lucide-react";
import { Button } from "../../components/Button";
import { attachmentUrl } from "../../api/client";
import type { AttachmentKind } from "../../api/types";
import {
  ACCEPTED_DOCUMENT_TYPES,
  ACCEPTED_PHOTO_TYPES,
} from "../../constants/limits";
import { MAIN_PHOTO_COPY, UPLOAD_COPY } from "./copy";
import type { Upload } from "./useUploads";
import styles from "./DropZone.module.css";

interface DropZoneProps {
  kind: AttachmentKind;
  title: string;
  formats: string;
  icon: ReactNode;
  uploads: Upload[];
  onFiles: (files: FileList, kind: AttachmentKind) => void;
  onRetry: (upload: Upload) => void;
  onRemove: (key: string) => void;
  variant?: "dashed" | "tile";
  multiple?: boolean;
  mainPhotoToken?: string;
  onMakeMain?: (token: string) => void;
}

function needsRetry(upload: Upload) {
  return (
    upload.status === "failed" ||
    upload.status === "linkFailed" ||
    upload.status === "checkFailed"
  );
}

/** Click or drop to upload; the native file input keeps it keyboard-operable. */
export function DropZone({
  kind,
  title,
  formats,
  icon,
  uploads,
  onFiles,
  onRetry,
  onRemove,
  variant = "dashed",
  multiple = true,
  mainPhotoToken,
  onMakeMain,
}: DropZoneProps) {
  const input = useRef<HTMLInputElement>(null);
  const [dragging, setDragging] = useState(false);
  const accept =
    kind === "photo" ? ACCEPTED_PHOTO_TYPES : ACCEPTED_DOCUMENT_TYPES;
  const onDrop = (event: DragEvent<HTMLLabelElement>) => {
    event.preventDefault();
    setDragging(false);
    if (event.dataTransfer.files.length > 0) {
      onFiles(event.dataTransfer.files, kind);
    }
  };
  const mine = uploads.filter((upload) => upload.kind === kind);
  const finishedPhotos = mine.filter(
    (upload) => upload.status === "done" && upload.attachment,
  );
  const canChooseMain = onMakeMain !== undefined && finishedPhotos.length > 1;
  const chooseMain = (token: string) => () => onMakeMain?.(token);
  return (
    <div className={styles.wrap}>
      <label
        className={styles.zone}
        data-variant={variant}
        data-dragging={dragging || undefined}
        onDragOver={(event) => {
          event.preventDefault();
          setDragging(true);
        }}
        onDragLeave={() => setDragging(false)}
        onDrop={onDrop}
      >
        <input
          ref={input}
          type="file"
          className="visually-hidden"
          accept={accept}
          multiple={multiple}
          onChange={(event) => {
            if (event.target.files && event.target.files.length > 0) {
              onFiles(event.target.files, kind);
            }
            event.target.value = "";
          }}
        />
        <span className={styles.icon}>{icon}</span>
        <span className={styles.title}>{title}</span>
        {variant === "dashed" && (
          <span className={styles.hint}>{UPLOAD_COPY.dragHint}</span>
        )}
        <span className={styles.hint}>{formats}</span>
      </label>
      {mine.length > 0 && (
        <ul className={styles.list}>
          {mine.map((upload) => (
            <li key={upload.key} data-status={upload.status}>
              {upload.status === "done" && upload.attachment?.hasPreview && (
                <img
                  className={styles.uploadThumbnail}
                  src={attachmentUrl(
                    upload.attachment.id,
                    "thumbnail",
                    upload.attachment.token,
                  )}
                  alt=""
                />
              )}
              <span className={styles.file}>
                <span className={styles.name}>{upload.file.name}</span>
                {upload.error && (
                  <span className={styles.error} role="alert">
                    {upload.error}
                  </span>
                )}
              </span>
              {upload.status === "checking" && (
                <span className={styles.hint} role="status">
                  {UPLOAD_COPY.checking}
                </span>
              )}
              {upload.status === "uploading" && (
                <progress
                  max={1}
                  value={upload.progress}
                  aria-label={`${UPLOAD_COPY.uploading} ${upload.file.name}`}
                />
              )}
              {upload.status === "linking" && (
                <span className={styles.hint} role="status">
                  {UPLOAD_COPY.linking}
                </span>
              )}
              {canChooseMain &&
                upload.status === "done" &&
                upload.attachment?.token && (
                  <button
                    type="button"
                    className={styles.mainChoice}
                    aria-pressed={upload.attachment.token === mainPhotoToken}
                    aria-label={
                      upload.attachment.token === mainPhotoToken
                        ? MAIN_PHOTO_COPY.isMain(upload.file.name)
                        : MAIN_PHOTO_COPY.makeMain(upload.file.name)
                    }
                    onClick={chooseMain(upload.attachment.token)}
                  >
                    <Star aria-hidden="true" />
                  </button>
                )}
              {needsRetry(upload) && (
                <button
                  type="button"
                  aria-label={UPLOAD_COPY.retryUpload(upload.file.name)}
                  onClick={() => onRetry(upload)}
                >
                  <RotateCcw aria-hidden="true" />
                </button>
              )}
              {upload.status === "linked" && (
                <span role="status" className={styles.hint}>
                  {UPLOAD_COPY.linked}
                </span>
              )}
              {upload.status !== "linking" && upload.status !== "linked" && (
                <button
                  type="button"
                  aria-label={
                    upload.status === "uploading"
                      ? UPLOAD_COPY.cancelUpload(upload.file.name)
                      : UPLOAD_COPY.removeFile(upload.file.name)
                  }
                  onClick={() => onRemove(upload.key)}
                >
                  <X aria-hidden="true" />
                </button>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export function FileRefreshNotice({
  refreshing,
  refresh,
}: {
  refreshing: boolean;
  refresh: () => void;
}) {
  return (
    <div role="alert">
      <p>{UPLOAD_COPY.refreshFailed}</p>
      <Button compact disabled={refreshing} onClick={refresh}>
        {UPLOAD_COPY.refreshFiles}
      </Button>
    </div>
  );
}
