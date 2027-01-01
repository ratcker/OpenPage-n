import { useId, useRef, useState } from 'react';

export function ProjectField({ label, error, hint, ...input }) {
  const id = useId();
  return (
    <div className="project-field">
      <label>
        {label && <span>{label}</span>}
        <input
          {...input}
          aria-invalid={Boolean(error) || undefined}
          aria-describedby={error || hint ? id : undefined}
        />
      </label>
      {error || hint ? (
        <small id={id} role={error ? 'alert' : undefined} className={error ? 'project-field-error' : undefined}>
          {error || hint}
        </small>
      ) : null}
    </div>
  );
}

export function ServiceFields({ row, number, canRemove, onRemove, onAccess, error, onEdit }) {
  const [port, setPort] = useState(row.port ?? '');
  const [routes, setRoutes] = useState(row.route ? [0] : []);
  const nextRoute = useRef(1);
  const addRouteButton = useRef(null);
  const key = `service_${row.id}`;
  const fieldError = (field, index) => (
    error?.field === field && error.index === index ? error.message : ''
  );

  function addRoute() {
    const id = nextRoute.current++;
    setRoutes(current => [...current, id]);
  }

  function removeRoute(id) {
    onEdit();
    setRoutes(current => current.filter(route => route !== id));
    addRouteButton.current.focus();
  }

  return (
    <fieldset className="project-service" aria-label={`Сервис ${number}`} onChange={onEdit}>
      <div className="ribbon-heading">
        <h3>Сервис {number}</h3>
        {canRemove && (
          <button type="button" className="projects-button" onClick={onRemove} aria-label={`Убрать сервис ${number}`}>
            Убрать сервис
          </button>
        )}
      </div>
      <div className="project-service-fields">
        <ProjectField
          label="Техническое имя"
          name={`${key}_name`}
          defaultValue={row.name}
          placeholder="api"
          maxLength="63"
          autoCapitalize="none"
          spellCheck={false}
          autoFocus={!row.name}
          required
          error={fieldError('name')}
        />
        <ProjectField
          label="Порт"
          name={`${key}_port`}
          value={port}
          onChange={event => setPort(event.target.value)}
          type="number"
          min="1"
          max="65535"
          placeholder="Без порта"
          error={fieldError('port')}
        />
        <ProjectField
          label="Dockerfile"
          name={`${key}_dockerfile`}
          defaultValue={row.dockerfile}
          placeholder="Dockerfile"
          required
          error={fieldError('dockerfile')}
        />
        <ProjectField
          label="Контекст сборки"
          name={`${key}_context`}
          placeholder="Каталог Dockerfile"
          error={fieldError('context')}
        />
      </div>
      {/* При смене порта сохраняем введённые пути, но без порта исключаем их из FormData. */}
      <fieldset className="project-routes" disabled={!port} hidden={!port}>
        <legend>Публичные маршруты</legend>
        {routes.map((id, index) => (
          <div className="project-route" key={id}>
            <ProjectField
              aria-label={`Публичный маршрут ${index + 1}`}
              name={`${key}_route`}
              defaultValue={id === 0 ? row.route : ''}
              autoFocus={id !== 0}
              placeholder="/api"
              maxLength="1024"
              spellCheck={false}
              required
              error={fieldError('route', index)}
            />
            <button
              type="button"
              className="projects-button"
              aria-label={`Убрать маршрут ${index + 1}`}
              onClick={() => removeRoute(id)}
            >
              Убрать
            </button>
          </div>
        ))}
        <button ref={addRouteButton} className="projects-button" type="button" onClick={addRoute}>Добавить маршрут</button>
        {!routes.length && <small>Без маршрутов сервис доступен только внутри проекта.</small>}
      </fieldset>
      {!port && <small>Фоновый сервис. Чтобы добавить публичные маршруты, укажите порт.</small>}
      <label className="project-toggle">
        <input
          type="checkbox"
          name={`${key}_database_access`}
          checked={Boolean(row.databaseAccess)}
          onChange={event => onAccess(event.target.checked)}
        />
        Нужен доступ к БД
      </label>
    </fieldset>
  );
}
