import KnowledgeCollection from '../KnowledgeCollection.jsx';
import BookCard from '../BookCard/BookCard.jsx';

function LoadingBooks({ label }) {
  return (
    <div className="book-grid" role="status" aria-label={label}>
      {[1, 2, 3].map((item) => (
        <div className="book-card book-card-loading" key={item} aria-hidden="true">
          <div className="book-cover" />
          <div>
            <span />
            <i />
          </div>
        </div>
      ))}
      <span className="visually-hidden">{label}</span>
    </div>
  );
}

export default function BookCollection({
  state,
  loadingLabel,
  library = false,
  renderBookAction,
  ...collection
}) {
  return (
    <KnowledgeCollection
      {...collection}
      state={state}
      loading={loadingLabel ? <LoadingBooks label={loadingLabel} /> : 'Загружаем книги…'}
    >
      <div className="book-grid">
        {state.items.map((item) => {
          const book = library ? item.book : item;
          return (
            <BookCard
              action={renderBookAction?.(book)}
              book={book}
              key={library ? item.id : book.id}
              readingPercentage={library ? item.reading_percentage : undefined}
            />
          );
        })}
      </div>
    </KnowledgeCollection>
  );
}
