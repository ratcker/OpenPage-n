import { useId, useRef, useState } from 'react';

import Dialog from '../../../../components/Dialog.jsx';
export default function BookConfirmationDialog({
  kicker,
  title,
  errorMessage,
  confirmLabel,
  pendingLabel,
  confirmClassName = '',
  onClose,
  onConfirm,
  children,
}) {
  const titleId = useId();
  const descriptionId = useId();
  const pendingRef = useRef(false);
  const [isPending, setIsPending] = useState(false);
  const [error, setError] = useState('');

  async function handleConfirm() {
    if (pendingRef.current) return;
    pendingRef.current = true;
    setIsPending(true);
    setError('');
    try {
      await onConfirm();
    } catch (requestError) {
      pendingRef.current = false;
      setIsPending(false);
      setError(errorMessage(requestError));
    }
  }

  function handleBackdropClick(event) {
    if (!isPending && event.target === event.currentTarget) onClose();
  }

  return (
    <div className="book-upload-backdrop" onMouseDown={handleBackdropClick}>
      <Dialog
        className="book-upload-dialog book-delete-dialog"
        busy={isPending}
        onClose={onClose}
        aria-labelledby={titleId}
        aria-describedby={descriptionId}
      >
        <div className="book-upload-heading">
          <div>
            <p className="section-kicker">{kicker}</p>
            <h2 id={titleId}>{title}</h2>
          </div>
          <button
            className="dialog-close"
            type="button"
            aria-label="Закрыть"
            disabled={isPending}
            onClick={onClose}
          >
            ×
          </button>
        </div>

        <div id={descriptionId} className="book-delete-copy">{children}</div>
        {error && <p className="book-upload-error" role="alert">{error}</p>}

        <div className="book-upload-actions">
          <button type="button" data-initial-focus disabled={isPending} onClick={onClose}>
            Отмена
          </button>
          <button
            className={confirmClassName || undefined}
            type="button"
            disabled={isPending}
            onClick={handleConfirm}
          >
            {isPending ? pendingLabel : confirmLabel}
          </button>
        </div>
      </Dialog>
    </div>
  );
}
