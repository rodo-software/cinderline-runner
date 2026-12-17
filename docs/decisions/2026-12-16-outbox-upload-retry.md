# Decision 2026-12-16-outbox-upload-retry

- **Status:** Accepted
- **Date:** 2026-12-16
- **Source:** Willem, answer A on the audit CLR-455's finding 7, as proposed; built in CLR-470.

## Decision

1. **The outbox's attachment upload is retried only when the request surely did not arrive**: a failed dial (connection refused, and with it the other dial-stage failures), a `503` or a `429`. After a timeout, a connection reset in mid-request, or a `502`/`504`, it is not retried: the app may have stored the files already, the upload carries no id the app could de-duplicate with, and `AddAttachments` stores every file it gets.
2. **`Unavailable` stays as it is for `poll` and `next`**: those requests carry an id, so repeating them is safe. The upload's rule is its own (`cinderline.UploadRetryable`).
3. **The accepted price**: when the app truly did not store the files and the answer was a timeout or a `502`/`504`, they are not attached at all, as the outbox is emptied after the upload attempt either way.

## Reason

Audit CLR-455 finding 7: the old rule repeated the whole multipart POST on any `Unavailable` error, which includes the client's own timeout, a reset connection and a `502`/`504` — exactly the cases where the app may have stored the files but its answer was lost. The repeat then attached every file twice; with 3 or more files the repeat was refused as over the app's 5-files-per-issue limit (`422`), and the log said "outbox not attached" although the files were attached. Willem chose option A of the finding's proposal: retry only when the request surely did not arrive.
