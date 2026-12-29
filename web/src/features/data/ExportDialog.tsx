import type { PreparedFile } from "../../api/types";
import { usePreparedDownload } from "./usePreparedDownload";
import { useId, useState, type FormEvent } from "react";
import { Button } from "../../components/Button";
import { Dialog } from "../../components/Dialog";
import { FormError } from "../../components/form/Field";
import { COMMON } from "../../constants/copy";
import { errorMessage } from "../account/errors";
import { EXPORT_COPY, DATA_COPY } from "./copy";
import type { ExportFormat } from "./useDataActions";
import styles from "./Data.module.css";

const FORMAT_OPTIONS: {
  format: ExportFormat;
  label: string;
  detail: string;
}[] = [
  { format: "csv", label: EXPORT_COPY.csv, detail: EXPORT_COPY.csvDetail },
  {
    format: "archive",
    label: EXPORT_COPY.archive,
    detail: EXPORT_COPY.archiveDetail,
  },
];

interface ExportDialogProps {
  open: boolean;
  onPrepare: (format: ExportFormat) => Promise<PreparedFile>;
  onDownload: (file: PreparedFile) => Promise<void>;
  onClose: () => void;
}

export function ExportDialog({
  open,
  onPrepare,
  onDownload,
  onClose,
}: ExportDialogProps) {
  const formId = useId();
  const [format, setFormat] = useState<ExportFormat>("csv");
  const {
    pending,
    busy,
    error,
    close,
    submit: deliver,
  } = usePreparedDownload(() => onPrepare(format), onDownload, onClose);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    void deliver();
  };

  return (
    <Dialog
      open={open}
      dismissible={!busy}
      title={EXPORT_COPY.title}
      onClose={close}
      footer={
        <>
          <Button disabled={busy} onClick={close}>
            {COMMON.cancel}
          </Button>
          <Button
            type="submit"
            form={formId}
            variant="primary"
            busy={busy}
            busyLabel={EXPORT_COPY.preparing}
          >
            {EXPORT_COPY.download}
          </Button>
        </>
      }
    >
      <form id={formId} onSubmit={submit} className="stack">
        <FormError message={errorMessage(error)} />
        {pending && (
          <p>
            {pending.filename} ·{" "}
            {DATA_COPY.availableUntil(
              new Date(pending.expiresAt).toLocaleTimeString(),
            )}
          </p>
        )}
        <fieldset disabled={busy || !!pending} className={styles.choices}>
          <legend className="visually-hidden">{EXPORT_COPY.legend}</legend>
          {FORMAT_OPTIONS.map((option) => (
            <label key={option.format} className={styles.choice}>
              <input
                type="radio"
                name="format"
                value={option.format}
                checked={format === option.format}
                onChange={() => setFormat(option.format)}
              />
              <span className={styles.choiceText}>
                {option.label}
                <span className={styles.choiceDetail}>{option.detail}</span>
              </span>
            </label>
          ))}
        </fieldset>
      </form>
    </Dialog>
  );
}
