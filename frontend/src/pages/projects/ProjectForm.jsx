import { useEffect, useId, useRef, useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';

import { createProject } from '../../api/projects.js';
import { previewAddress } from './projectDomain.js';
import VariableFields from './VariableFields.jsx';

const serviceNames = ['frontend', 'backend'];

function readVariables(fields, name, usedKeys) {
  const values = fields.getAll(`${name}_value`);
  const entries = [];

  fields.getAll(`${name}_key`).forEach((rawKey, index) => {
    const key = rawKey.trim();
    const value = values[index];
    if (!key && value === '') return;
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) {
      throw new Error('В ключах переменных и секретов можно использовать латинские буквы, цифры и подчёркивания. Первый символ не может быть цифрой.');
    }
    if (usedKeys.has(key)) {
      throw new Error('Ключи переменных окружения и секретов должны быть уникальными.');
    }
    usedKeys.add(key);
    entries.push([key, value]);
  });

  return Object.fromEntries(entries);
}

function readProject(form) {
  const fields = new FormData(form);
  const services = {};
  for (const service of serviceNames) {
    if (!fields.has(service)) continue;
    const dockerfile = fields.get(`${service}_dockerfile`).trim();
    const context = fields.get(`${service}_context`).trim();
    const port = fields.get(`${service}_port`);
    services[service] = {
      dockerfile,
      ...(context && { context }),
      ...(port && { port: Number(port) }),
    };
  }
  if (!Object.keys(services).length) {
      throw new Error('Включите хотя бы один сервис, frontend или backend.');
  }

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
  return Array.isArray(value) ? value.filter((item) => typeof item === 'string').join(' ') : '';
}

function ProjectField({ label, error, hint, ...input }) {
  const id = useId();
  return (
    <div className="project-field">
      <label>
        <span>{label}</span>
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

function ServiceFields({ name, label, defaultChecked = false }) {
  const [enabled, setEnabled] = useState(defaultChecked);
  const fieldsId = useId();

  return (
    <div className="project-service">
      <label className="project-toggle">
        <input
          type="checkbox"
          name={name}
          checked={enabled}
          aria-controls={fieldsId}
          onChange={(event) => setEnabled(event.target.checked)}
        />
        {label}
      </label>
      <div id={fieldsId} hidden={!enabled}>
        <fieldset className="project-service-fields" disabled={!enabled} aria-label={`Настройки ${label}`}>
          <ProjectField label="Dockerfile" name={`${name}_dockerfile`} placeholder="Dockerfile" required />
          <ProjectField label="Контекст сборки" name={`${name}_context`} placeholder="Каталог Dockerfile" />
          <ProjectField
            label="Порт"
            name={`${name}_port`}
            type="number"
            min="1"
            max="65535"
            placeholder={name === 'frontend' ? '80' : '8000'}
          />
        </fieldset>
      </div>
    </div>
  );
}

export default function ProjectForm() {
  const navigate = useNavigate();
  const [subdomain, setSubdomain] = useState('');
  const [pending, setPending] = useState(false);
  const [errors, setErrors] = useState({});
  const submitting = useRef(false);
  const active = useRef(false);
  const address = previewAddress(subdomain);

  useEffect(() => {
    active.current = true;
    return () => { active.current = false; };
  }, []);

  async function handleSubmit(event) {
    event.preventDefault();
    if (submitting.current) return;

    let data;
    try {
      data = readProject(event.currentTarget);
    } catch (error) {
      setErrors({ config: error.message });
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
      if (error.status === 503 && error.data?.project?.id) {
        navigate('/projects', { replace: true, state: { notice: 'saved' } });
      } else if (error.status === 409 && error.data?.code === 'project_limit') {
        navigate('/projects', { replace: true, state: { notice: 'limit' } });
      } else if (error.status === 409 && error.data?.code === 'subdomain_conflict') {
        setErrors({ subdomain: 'Этот поддомен уже занят.' });
      } else if (error.status === 503) {
        setErrors({ general: error.data?.detail || 'Регистрация сейчас недоступна. Попробуйте позже.' });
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
    <form method="post" onSubmit={handleSubmit} aria-label="Создание проекта" aria-busy={pending}>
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
          {address && (
            <p className="project-address">
              Адрес проекта <code>{address}</code>
            </p>
          )}
        </section>

        <section className="projects-panel">
          <h2>Сервисы</h2>
          <ServiceFields name="frontend" label="Frontend" defaultChecked />
          <ServiceFields name="backend" label="Backend" />
        </section>

        <section className="projects-panel">
          <h2>База данных</h2>
          <label className="project-toggle">
            <input type="checkbox" name="postgresql" />
            Включить PostgreSQL
          </label>
        </section>

        <VariableFields name="env" />
        <VariableFields name="secrets" secret />

        {(errors.config || errors.general) && (
          <p className="projects-notice project-error" role="alert">{errors.config || errors.general}</p>
        )}
        <div className="project-actions">
          <Link className="projects-button" to="/projects">Отмена</Link>
          <button type="submit" className="primary-button" disabled={pending}>
            {pending ? 'Регистрируем…' : 'Создать проект'}
          </button>
        </div>
      </fieldset>
    </form>
  );
}
