import CollectionPagination from './CollectionPagination.jsx';

export default function KnowledgeCollection({
  loading,
  children,
  className = '',
  id,
  title,
  paginationLabel = `Страницы: ${title}`,
  action,
  state,
  page,
  emptyTitle,
  emptyDescription,
  errorTitle,
  onPageChange,
}) {
  let content;

  if (state.status === 'loading') {
    content = typeof loading === 'string' ? (
      <div className="knowledge-message" role="status">
        <h3>{loading}</h3>
      </div>
    ) : loading;
  } else if (state.status === 'error') {
    content = (
      <div className="knowledge-message" role="alert">
        <h3>{errorTitle}</h3>
        <p>Попробуйте открыть раздел немного позже.</p>
      </div>
    );
  } else if (state.items.length === 0) {
    content = (
      <div className="knowledge-message">
        <h3>{emptyTitle}</h3>
        {emptyDescription && <p>{emptyDescription}</p>}
      </div>
    );
  } else {
    content = children;
  }

  return (
    <section
      className={`knowledge-catalog ${className}`.trim()}
      aria-labelledby={id}
    >
      <div className="knowledge-section-heading">
        <h2 id={id}>{title}</h2>
        {action}
      </div>
      {content}
      {state.status === 'success' && (
        <CollectionPagination
          label={paginationLabel}
          state={state}
          page={page}
          onPageChange={onPageChange}
        />
      )}
    </section>
  );
}
