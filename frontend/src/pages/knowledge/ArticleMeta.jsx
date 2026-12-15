import { Link } from 'react-router-dom';

const dateFormat = new Intl.DateTimeFormat('ru-RU', {
  day: 'numeric',
  month: 'long',
  year: 'numeric',
});

export default function ArticleMeta({ article, compact = false }) {
  const { author, created_at: createdAt, visibility } = article;

  return (
    <div className={compact ? 'article-card-meta' : 'article-reading-meta'}>
      {author?.id ? (
        <Link to={`/knowledge/authors/${author.id}`}>
          {author.avatar_url && (
            <img src={author.avatar_url} alt="" loading={compact ? 'lazy' : undefined} />
          )}
          {author.display_name}
        </Link>
      ) : (
        <span>{author?.display_name || 'Автор не указан'}</span>
      )}
      {createdAt && <time dateTime={createdAt}>{dateFormat.format(new Date(createdAt))}</time>}
      {visibility === 'private' && <span className="article-visibility">Приватная</span>}
    </div>
  );
}
