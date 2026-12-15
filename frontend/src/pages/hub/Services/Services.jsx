import { ArticleIcon, BookIcon, LibraryIcon } from '../../../components/Icons.jsx';
import ServiceCard from '../../../components/ServiceCard/ServiceCard.jsx';

const services = [
  { to: '/knowledge', title: 'Книги', description: 'Книги в открытом доступе', icon: <BookIcon /> },
  { to: '/knowledge?tab=articles', title: 'Статьи', description: 'Публикации сообщества', icon: <ArticleIcon /> },
  { to: '/knowledge/library', title: 'Моя библиотека', description: 'Ваши книги и прогресс чтения', icon: <LibraryIcon /> },
];

export default function Services() {
  return (
    <section className="container hub-catalog" aria-labelledby="services-title">
      <h2 id="services-title">Сервисы</h2>
      <div className="hub-services-grid">
        {services.map(service => <ServiceCard key={service.to} {...service} />)}
      </div>
    </section>
  );
}
