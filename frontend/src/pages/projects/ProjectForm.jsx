import { useEffect, useId, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';

import { createProject } from '../../api/projects.js';
import { previewAddress } from './projectDomain.js';
import { ProjectField, ServiceFields } from './ProjectFields.jsx';
import { initialServices, maxServices, readServices } from './projectServices.js';
import VariableFields from './VariableFields.jsx';

function readVariables(fields, name, usedKeys) {
  const values = fields.getAll(`${name}_value`);
  const entries = [];

  fields.getAll(`${name}_key`).forEach((rawKey, index) => {
    const key = rawKey.trim();
    const value = values[index];
    if (!key && value === '') return;
    const invalidKey = (message) => new Error(message, { cause: { name, index } });
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) {
      throw invalidKey('В ключах переменных и секретов можно использовать латинские буквы, цифры и подчёркивания. Первый символ не может быть цифрой.');
    }
    if (usedKeys.has(key)) {
      throw invalidKey('Ключи переменных окружения и секретов должны быть уникальными.');
    }
    usedKeys.add(key);
    entries.push([key, value]);
  });

  return Object.fromEntries(entries);
}

function readProject(form, rows) {
  const fields = new FormData(form);
  const services = readServices(fields, rows);

  // Переменные и секреты попадают в одно окружение сервиса, поэтому имена проверяем вместе.
  const usedKeys = new Set();
  return {
    name: fields.get('name').trim(),
    repo_url: fields.get('repo_url').trim(),
    subdomain: fields.get('subdomain').trim(),
    config: {
      services,
      postgresql: { enabled: fields.has('postgresql') },
      env: readVariables(fields, 'env', usedKeys),
      secrets: readVariables(fields, 'secrets', usedKeys),
    },
  };
}

function errorText(value) {
  if (typeof value === 'string') return value;
  if (!value || typeof value !== 'object') return '';
  return Object.values(value).map(errorText).filter(Boolean).join(' ');
}

export default function ProjectForm({ baseDomain, canSubmit }) {
  const navigate = useNavigate();
  const [services, setServices] = useState(initialServices);
  const nextService = useRef(initialServices.length);
  // Явно включённую БД оставляем и после удаления последнего получателя реквизитов.
  const [explicitPostgresql, setExplicitPostgresql] = useState(false);
  const needsDatabase = services.some(row => row.databaseAccess);
  const [subdomain, setSubdomain] = useState('');
  const [pending, setPending] = useState(false);
  const [errors, setErrors] = useState({});
  const submitting = useRef(false);
  const active = useRef(false);
  const form = useRef(null);
  const messageId = useId();
  const address = previewAddress(subdomain, baseDomain);

  useEffect(() => {
    active.current = true;
    return () => { active.current = false; };
  }, []);

  useEffect(() => {
    if (pending) return;
    const target = form.current.querySelector('[aria-invalid="true"], .project-error');
    if (!target) return;
    const options = form.current.querySelector('.extra-options');
    if (errors.config && options.querySelector('.project-variable-row, input:checked')) {
      options.open = true;
    }
    target.focus();
  }, [errors, pending]);

  function addService() {
    const id = nextService.current++;
    setServices(current => [...current, { id }]);
  }

  function removeService(id) {
    if (errors.service) setErrors({});
    setServices(current => current.filter(row => row.id !== id));
    const remaining = services.find(row => row.id !== id);
    form.current.elements.namedItem(`service_${remaining.id}_name`).focus();
  }

  function togglePostgresql(enabled) {
    setExplicitPostgresql(enabled);
    if (!enabled) setServices(current => current.map(row => ({ ...row, databaseAccess: false })));
  }

  function clearVariableError() {
    if (errors.variable) setErrors({});
  }

  async function handleSubmit(event) {
    event.preventDefault();
    if (!canSubmit || submitting.current) return;

    let data;
    try {
      data = readProject(event.currentTarget, services);
    } catch (error) {
      if (error.cause?.rowId != null) {
        setErrors({ service: { ...error.cause, message: error.message } });
      } else {
        setErrors({ config: error.message, variable: error.cause });
      }
      return;
    }

    submitting.current = true;
    setPending(true);
    setErrors({});
    try {
      await createProject(data);
      if (active.current) navigate('/projects', { replace: true, state: { notice: 'created' } });
    } catch (error) {
      if (!active.current) return;
      // Проект уже мог сохраниться, даже если движок не подтвердил регистрацию.
      if (error.status === 503 && error.data?.project?.id) {
        navigate('/projects', { replace: true, state: { notice: 'saved' } });
      } else if (error.status === 409 && error.data?.code === 'project_limit') {
        navigate('/projects', { replace: true, state: { notice: 'limit' } });
      } else if (error.status === 409 && error.data?.code === 'subdomain_conflict') {
        setErrors({ subdomain: 'Этот поддомен уже занят.' });
      } else if (error.status === 503) {
        const message = errorText(error.data?.detail) || 'Регистрация сейчас недоступна. Попробуйте позже.';
        setErrors(error.data?.code === 'encryption_unavailable' ? { config: message } : { general: message });
      } else if (error.status === 400) {
        const fields = ['name', 'repo_url', 'subdomain', 'config'];
        const fieldErrors = fields.map((field) => [field, errorText(error.data?.[field])]);
        const general = errorText(error.data?.detail ?? error.data?.non_field_errors);
        setErrors({
          ...Object.fromEntries(fieldErrors),
          general: general || (fieldErrors.some(([, message]) => message) ? '' : error.message),
        });
      } else {
        setErrors({ general: error.message });
      }
    } finally {
      submitting.current = false;
      if (active.current) setPending(false);
    }
  }

  return (
    <form ref={form} method="post" onSubmit={handleSubmit} aria-label="Создание проекта" aria-busy={pending}>
      <fieldset className="project-form" disabled={pending}>
        <section className="projects-panel">
          <h2>Репозиторий и адрес</h2>
          <ProjectField label="Название проекта" name="name" maxLength="255" required error={errors.name} />
          <ProjectField
            label="URL репозитория"
            name="repo_url"
            type="url"
            maxLength="200"
            placeholder="https://github.com/owner/repository"
            required
            error={errors.repo_url}
            hint={<>Платформа отслеживает ветку <code>openpage</code>.</>}
          />
          <ProjectField
            label="Поддомен"
            name="subdomain"
            value={subdomain}
            onChange={(event) => setSubdomain(event.target.value)}
            placeholder="мой-проект"
            autoCapitalize="none"
            spellCheck={false}
            required
            error={errors.subdomain}
            hint="Одна метка на кириллице или латинице."
          />
        </section>

        <section className="projects-panel">
          <h2>Сервисы</h2>
          {services.map((row, index) => (
            <ServiceFields
              key={row.id}
              row={row}
              number={index + 1}
              canRemove={services.length > 1}
              onRemove={() => removeService(row.id)}
              onAccess={checked => setServices(current => current.map(item =>
                item.id === row.id ? { ...item, databaseAccess: checked } : item))}
              error={errors.service?.rowId === row.id ? errors.service : null}
              onEdit={() => { if (errors.service) setErrors({}); }}
            />
          ))}
          <button
            type="button"
            className="projects-button"
            disabled={services.length >= maxServices}
            onClick={addService}
          >
            Добавить сервис
          </button>
          <small>До {maxServices} сервисов. После создания проекта изменить их имена нельзя.</small>
          {needsDatabase && <small role="status">Для выбранных сервисов будет включена общая PostgreSQL.</small>}
        </section>

        <details className="extra-options">
          <summary>Дополнительные настройки</summary>
          <section className="projects-panel">
            <h2>База данных</h2>
            <label className="project-toggle">
              <input
                type="checkbox"
                name="postgresql"
                checked={explicitPostgresql || needsDatabase}
                onChange={event => togglePostgresql(event.target.checked)}
              />
              Включить PostgreSQL
            </label>
            <small>{needsDatabase
              ? 'Отключение PostgreSQL снимет отметки доступа к БД у всех сервисов.'
              : 'Чтобы передать реквизиты подключения, отметьте «Нужен доступ к БД» у выбранных сервисов.'}</small>
          </section>

          {['env', 'secrets'].map((name) => (
            <VariableFields
              key={name}
              name={name}
              secret={name === 'secrets'}
              errorIndex={errors.variable?.name === name ? errors.variable.index : null}
              errorId={messageId}
              onEdit={clearVariableError}
            />
          ))}
        </details>

        {(errors.config || errors.general) && (
          <p id={messageId} className="projects-notice project-error" role="alert" tabIndex={-1}>
            {errors.config || errors.general}
          </p>
        )}
        <div className="project-submit">
          <p className="project-address">Адрес проекта <code>{address || '—'}</code></p>
          <div className="project-actions">
            <Link className="projects-button" to="/projects">Отмена</Link>
            <button type="submit" className="primary-button" disabled={pending || !canSubmit}>
              {pending ? 'Регистрируем…' : 'Создать проект'}
            </button>
          </div>
        </div>
      </fieldset>
    </form>
  );
}
