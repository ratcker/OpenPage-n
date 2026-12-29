import { removeBookFromLibrary } from '../../../../api/knowledge.js';
import BookConfirmationDialog from './BookConfirmationDialog.jsx';

function removeErrorMessage(error) {
  if (error.status === 404) return 'Книга уже убрана из библиотеки.';
  return 'Не удалось убрать книгу из библиотеки. Попробуйте ещё раз.';
}

export default function BookLibraryRemoveDialog({ book, onClose, onRemoved }) {
  return (
    <BookConfirmationDialog
      kicker="Личная библиотека"
      title="Убрать из библиотеки?"
      errorMessage={removeErrorMessage}
      confirmLabel="Убрать из библиотеки"
      pendingLabel="Убираем…"
      confirmClassName="primary-button"
      onClose={onClose}
      onConfirm={async () => {
        await removeBookFromLibrary(book.id);
        onRemoved(book.id);
      }}
    >
      <p>Книга «{book.title}» останется в каталоге и у других читателей.</p>
      <p>Ваш сохранённый прогресс чтения будет сброшен.</p>
    </BookConfirmationDialog>
  );
}
