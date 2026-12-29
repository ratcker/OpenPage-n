import { deleteKnowledgeBook } from '../../../../api/knowledge.js';
import BookConfirmationDialog from './BookConfirmationDialog.jsx';

function deleteErrorMessage(error) {
  if (error.status === 403) return 'У вас нет права удалять эту книгу.';
  if (error.status === 404) return 'Книга уже удалена или не найдена.';
  return 'Не удалось удалить книгу. Проверьте соединение и попробуйте ещё раз.';
}

export default function BookDeleteDialog({ book, onClose, onDeleted }) {
  return (
    <BookConfirmationDialog
      kicker="Опасное действие"
      title="Удалить книгу?"
      errorMessage={deleteErrorMessage}
      confirmLabel="Удалить книгу"
      pendingLabel="Удаляем…"
      confirmClassName="book-delete-confirm"
      onClose={onClose}
      onConfirm={async () => {
        await deleteKnowledgeBook(book.id);
        onDeleted();
      }}
    >
      <p>Книга «{book.title}» исчезнет у всех читателей.</p>
      <p>Будут удалены записи из личных библиотек и весь прогресс чтения.</p>
    </BookConfirmationDialog>
  );
}
