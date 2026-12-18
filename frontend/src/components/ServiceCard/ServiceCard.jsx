import { Link } from 'react-router-dom';

export default function ServiceCard({ to, title, description, icon }) {
  return (
    <Link className="service-tile" to={to} aria-label={title}>
      {icon}
      <div>
        <h3>{title}</h3>
        <p>{description}</p>
      </div>
      <svg className="service-tile-arrow" viewBox="0 0 24 24" aria-hidden="true">
        <path d="M4 12h16m-6-6 6 6-6 6" />
      </svg>
    </Link>
  );
}
