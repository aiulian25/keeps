import type { Attachment } from "../../api/types";

/** Keep the token with its file when moving the chosen main photo first. */
export function attachmentFields(files: Attachment[], mainPhotoToken?: string) {
  const main = files.find((file) => file.token === mainPhotoToken);
  const ordered = main
    ? [main, ...files.filter((file) => file !== main)]
    : files;
  return {
    attachmentIds: ordered.map((file) => file.id),
    attachmentTokens: ordered.map((file) => file.token ?? ""),
  };
}
