import ArticleCard from './ArticleCard/ArticleCard.jsx';
import KnowledgeCollection from './KnowledgeCollection.jsx';

export default function ArticleCollection({ state, ...collection }) {
  return (
    <KnowledgeCollection {...collection} state={state} loading="Загружаем статьи…">
      <div className="article-grid">
        {state.items.map(article => <ArticleCard article={article} key={article.id} />)}
      </div>
    </KnowledgeCollection>
  );
}
