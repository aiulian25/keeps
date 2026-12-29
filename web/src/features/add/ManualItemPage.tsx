import { useEffect, useRef, useState, type FormEvent } from "react";
import { Box, Camera, FileText, Layers, ReceiptText } from "lucide-react";
import { useLocation } from "react-router";
import { newIdempotencyKey } from "../../api/client";
import { itemsApi } from "../../api/endpoints";
import type { ItemInput } from "../../api/types";
import { Button } from "../../components/Button";
import { FormError } from "../../components/form/Field";
import { PageHeader } from "../../components/shell/PageHeader";
import { COMMON } from "../../constants/copy";
import { useSession } from "../../session/SessionContext";
import { UPLOAD_COPY } from "../attachments/copy";
import { DropZone } from "../attachments/DropZone";
import { attachmentFields } from "../attachments/mainPhoto";
import { useUploads } from "../attachments/useUploads";
import { ITEM_COPY } from "../items/copy";
import { ItemFields } from "../items/ItemFields";
import { emptyItemInput } from "../items/itemInput";
import { MANUAL_COPY, MANUAL_DRAFT_STORAGE_KEY, PRESET_COPY } from "./copy";
import { hasPurchaseId, type ManualItemState } from "./manualState";
import {
  clearDraft,
  readManualDraft,
  writeManualDraft,
  type ManualDraft,
} from "./sessionDraft";
import { mentionsLink, notesWithLink } from "./sourceReference";
import { ROUTES } from "../../constants/routes";
import { useGoBack } from "../../hooks/useGoBack";
import { useItemSave } from "./useItemSave";
import { PRESET_GROUP_FIELDS } from "./presets";
import { CapturePresetDialog } from "./CapturePresetDialog";
import styles from "./Add.module.css";

function inputFromHandover(handover: ManualItemState): ItemInput {
  const input: ItemInput = { ...emptyItemInput(), ...handover.fields };
  input.seller = handover.seller || input.seller;
  input.orderReference = handover.orderReference || input.orderReference;
  input.purchaseDate = handover.purchaseDate ?? input.purchaseDate;
  input.purchaseId = handover.purchaseId ?? input.purchaseId;
  input.purchaseCreatedAt =
    handover.purchaseCreatedAt ?? input.purchaseCreatedAt;
  return input;
}

/**
 * Where the form starts. A refresh (the same history entry) resumes its own
 * draft, so the hand-over that opened it is used only once. A new hand-over
 * starts fresh; a visit without one picks up a draft left from earlier.
 */
function startingDraft(entry: string, handover: ManualItemState): ManualDraft {
  const stored = readManualDraft(MANUAL_DRAFT_STORAGE_KEY);
  const handedOver = Object.keys(handover).length > 0;
  const resumable = stored !== null && (stored.entry === entry || !handedOver);
  if (resumable) {
    return {
      ...stored,
      entry,
      idempotencyKey: stored.idempotencyKey || newIdempotencyKey(),
    };
  }
  const input = inputFromHandover(handover);
  const notes = handover.url
    ? notesWithLink(input.notes, handover.url)
    : input.notes;
  return {
    entry,
    input: { ...input, notes: notes ?? input.notes },
    pendingLink: notes === undefined ? handover.url : undefined,
    idempotencyKey: newIdempotencyKey(),
    uploads: handover.uploads ?? [],
    unfinishedUploads: 0,
    mainPhotoToken: handover.mainPhotoToken,
  };
}

/** Panel 07: only the name is required; files upload while you type. */
export function ManualItemPage() {
  const leave = useGoBack(ROUTES.items);
  const location = useLocation();
  const handover = (location.state ?? {}) as ManualItemState;
  const { account } = useSession();
  const [start] = useState(() => startingDraft(location.key, handover));
  // Older handovers put bare IDs in the form. Resolving those numbers now
  // could silently select a different upload, so only restore named rows.
  const unverifiedFiles =
    start.unverifiedFiles || !!start.input.attachmentIds?.length;
  const [input, setInput] = useState<ItemInput>(() => ({
    ...emptyItemInput(),
    ...start.input,
    attachmentIds: [],
    attachmentTokens: undefined,
  }));
  const [pendingLink, setPendingLink] = useState(start.pendingLink);
  const source = handover.url || start.pendingLink;
  const linkInNotes = source && mentionsLink(input.notes, source);
  const withLink = pendingLink
    ? notesWithLink(input.notes, pendingLink)
    : undefined;
  // Older history entries could promise sharing with only an item name.
  // A restored draft also remembers an explicit choice to save separately.
  const [purchaseUnavailable, setPurchaseUnavailable] = useState(
    start.purchaseUnavailable ??
      (!hasPurchaseId(input.purchaseId) &&
        (input.purchaseId !== 0 ||
          !!input.purchaseCreatedAt ||
          !!handover.purchaseItemName ||
          handover.purchaseId !== undefined)),
  );
  const sharing = hasPurchaseId(input.purchaseId) && !purchaseUnavailable;
  const uploads = useUploads(undefined, start.uploads);
  const [presetsOpen, setPresetsOpen] = useState(false);
  const [chosenPhoto, setChosenPhoto] = useState(start.mainPhotoToken);
  const photos = uploads.completed.filter((file) => file.kind === "photo");
  const mainPhoto =
    photos.find((photo) => photo.token === chosenPhoto) ?? photos[0];
  const { saving, formError, fieldErrors, setFieldErrors, save } = useItemSave(
    (error) => {
      if (error.code === "attachment_not_found") {
        uploads.checkCompleted();
        return false;
      }
      if (error.code !== "purchase_not_found") {
        return false;
      }
      setPurchaseUnavailable(true);
      return true;
    },
  );
  const invoiceZone = useRef<HTMLDivElement>(null);

  useEffect(() => {
    // Keep original metadata during validation, outages and expiry so a
    // second refresh cannot drop a selection before the user removes it.
    const files = uploads.uploads.flatMap((upload) =>
      upload.attachment ? [upload.attachment] : [],
    );
    writeManualDraft(MANUAL_DRAFT_STORAGE_KEY, {
      entry: start.entry,
      input,
      pendingLink,
      purchaseUnavailable,
      idempotencyKey: start.idempotencyKey,
      uploads: files,
      unverifiedFiles,
      unfinishedUploads: uploads.uploads.length - files.length,
      mainPhotoToken: chosenPhoto,
    });
  }, [
    start,
    input,
    pendingLink,
    purchaseUnavailable,
    uploads.uploads,
    chosenPhoto,
    unverifiedFiles,
  ]);

  useEffect(() => {
    if (handover.focusInvoice) {
      invoiceZone.current?.querySelector("input")?.focus();
    }
    // Focus is placed once, on arrival.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (pendingLink || purchaseUnavailable || !uploads.ready || saving) {
      return;
    }
    if (input.name.trim() === "") {
      setFieldErrors({ name: MANUAL_COPY.nameRequired });
      return;
    }
    const files = attachmentFields(uploads.completed, mainPhoto?.token);
    save(
      () => itemsApi.create({ ...input, ...files }, start.idempotencyKey),
      () => clearDraft(MANUAL_DRAFT_STORAGE_KEY),
    );
  };

  const saveLabel = uploads.busy
    ? MANUAL_COPY.waitingForUploads
    : ITEM_COPY.saveItem;

  return (
    <>
      <form className={styles.manual} onSubmit={submit} noValidate>
        <PageHeader
          title={MANUAL_COPY.title}
          icon={<Box aria-hidden="true" />}
        />
        <FormError message={formError} />
        {purchaseUnavailable && (
          <div className={styles.notes}>
            <FormError message={MANUAL_COPY.purchaseUnavailable} />
            <Button
              compact
              autoFocus
              className={styles.inlineAction}
              onClick={() => {
                setInput({
                  ...input,
                  purchaseId: 0,
                  purchaseCreatedAt: undefined,
                });
                setPurchaseUnavailable(false);
              }}
            >
              {MANUAL_COPY.continueWithoutSharing}
            </Button>
          </div>
        )}
        {pendingLink && (
          <div className={styles.notes}>
            <p className="small" role="status">
              {withLink === undefined
                ? MANUAL_COPY.linkTooLong
                : MANUAL_COPY.linkFits}
            </p>
            <p className="muted small">{pendingLink}</p>
            <Button
              compact
              className={styles.inlineAction}
              disabled={withLink === undefined}
              onClick={() => {
                if (withLink === undefined) return;
                setInput({ ...input, notes: withLink });
                setPendingLink(undefined);
              }}
            >
              {MANUAL_COPY.addLink}
            </Button>
            <Button
              compact
              className={styles.inlineAction}
              onClick={() => setPendingLink(undefined)}
            >
              {MANUAL_COPY.omitLink}
            </Button>
          </div>
        )}
        {(linkInNotes || sharing || unverifiedFiles) && (
          <div className={styles.notes}>
            {source && linkInNotes && (
              <p className="muted small">{MANUAL_COPY.linkInNotes(source)}</p>
            )}
            {sharing && (
              <p className="muted small">
                {handover.purchaseItemName &&
                  handover.purchaseId === input.purchaseId &&
                  MANUAL_COPY.samePurchase(handover.purchaseItemName)}{" "}
                {MANUAL_COPY.sharedPurchaseFacts}
              </p>
            )}
            {unverifiedFiles && (
              <p className="muted small">{MANUAL_COPY.unverifiedFiles}</p>
            )}
          </div>
        )}
        {start.unfinishedUploads > 0 && (
          <p className="muted small">
            {MANUAL_COPY.chooseAgain(start.unfinishedUploads)}
          </p>
        )}
        <ItemFields
          value={input}
          onChange={(next) => {
            if (pendingLink && mentionsLink(next.notes, pendingLink)) {
              setPendingLink(undefined);
            }
            setInput(next);
          }}
          errors={fieldErrors}
          currency={account?.currency ?? ""}
          autoFocusName={!handover.focusInvoice && !purchaseUnavailable}
          detailsOpen={Boolean(start.input.room || source)}
          detailsStart={
            <div>
              <Button
                compact
                icon={<Layers aria-hidden="true" />}
                onClick={() => setPresetsOpen(true)}
              >
                {PRESET_COPY.use}
              </Button>
            </div>
          }
          uploads={
            <div className={styles.zones}>
              <DropZone
                kind="photo"
                title={UPLOAD_COPY.addPhoto}
                formats={UPLOAD_COPY.photoFormats}
                icon={<Camera aria-hidden="true" />}
                uploads={uploads.uploads}
                onFiles={uploads.add}
                onRetry={uploads.retry}
                onRemove={uploads.remove}
                mainPhotoToken={mainPhoto?.token}
                onMakeMain={setChosenPhoto}
              />
              <div ref={invoiceZone} className={styles.zoneSlot}>
                <DropZone
                  kind="invoice"
                  title={UPLOAD_COPY.addInvoice}
                  formats={UPLOAD_COPY.documentFormats}
                  icon={<ReceiptText aria-hidden="true" />}
                  uploads={uploads.uploads}
                  onFiles={uploads.add}
                  onRetry={uploads.retry}
                  onRemove={uploads.remove}
                />
              </div>
              <DropZone
                kind="document"
                title={UPLOAD_COPY.addDocument}
                formats={UPLOAD_COPY.documentFormats}
                icon={<FileText aria-hidden="true" />}
                uploads={uploads.uploads}
                onFiles={uploads.add}
                onRetry={uploads.retry}
                onRemove={uploads.remove}
              />
            </div>
          }
        />
        <div className={styles.actions}>
          <Button
            variant="ghost"
            onClick={() => {
              clearDraft(MANUAL_DRAFT_STORAGE_KEY);
              leave();
            }}
          >
            {COMMON.cancel}
          </Button>
          <Button
            type="submit"
            variant="primary"
            busy={saving}
            busyLabel={COMMON.saving}
            disabled={!!pendingLink || !uploads.ready || purchaseUnavailable}
          >
            {saveLabel}
          </Button>
        </div>
      </form>
      <CapturePresetDialog
        open={presetsOpen}
        input={input}
        onApply={setInput}
        onGroupErrors={(groups) =>
          setFieldErrors((previous) => {
            const next = Object.fromEntries(
              Object.entries(previous).filter(
                ([key]) => !PRESET_GROUP_FIELDS.includes(key),
              ),
            );
            return { ...next, ...groups };
          })
        }
        onClose={() => setPresetsOpen(false)}
      />
    </>
  );
}
