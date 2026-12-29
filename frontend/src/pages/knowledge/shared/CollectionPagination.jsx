export default function CollectionPagination({ label, page, state, onPageChange }) {
  if (!state.next && !state.previous) return null;

  return (
    <nav className="knowledge-pagination" aria-label={label}>
      <button
        type="button"
        disabled={!state.previous}
        onClick={() => onPageChange(page - 1)}
      >
        Назад
      </button>
      <span>Страница {page}</span>
      <button
        type="button"
        disabled={!state.next}
        onClick={() => onPageChange(page + 1)}
      >
        Далее
      </button>
    </nav>
  );
}
