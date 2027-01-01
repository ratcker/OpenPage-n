import { authorizedRequest, authorizedRequestWithHeaders, invalidResponse } from './client.js';

const PROJECTS_URL = '/api/projects/';

function validService(service) {
  return typeof service?.id === 'string' && typeof service.dockerfile === 'string'
    && typeof service.context === 'string' && typeof service.database_access === 'boolean'
    && (service.port === null || (Number.isInteger(service.port) && service.port > 0 && service.port <= 65535))
    && Array.isArray(service.routes) && service.routes.every(route => typeof route === 'string')
    && (service.port !== null || !service.routes.length);
}

export async function getProjects() {
  const { data: projects, headers } = await authorizedRequestWithHeaders(PROJECTS_URL);
  if (!Array.isArray(projects) || !projects.every(project =>
    typeof project?.id === 'string' && typeof project.name === 'string'
    && typeof project.postgresql_enabled === 'boolean'
    && project.services && typeof project.services === 'object' && !Array.isArray(project.services)
    && Object.keys(project.services).length > 0 && Object.values(project.services).every(validService)
    && (project.domain == null || typeof project.domain === 'string')
    && (project.repo_url == null || typeof project.repo_url === 'string')
  )) throw invalidResponse();
  return {
    projects,
    baseDomain: headers.get('X-Projects-Base-Domain'),
    // У старых версий API нет заголовков. Форма остаётся доступной без предпросмотра.
    registrationAvailable: headers.get('X-Projects-Registration-Available') !== 'false',
  };
}

export function createProject(data) {
  return authorizedRequest(PROJECTS_URL, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(data),
  });
}

function validStep(step) {
  return typeof step?.stage === 'string' && typeof step.reason === 'string'
    && (step.events == null || (Array.isArray(step.events)
      && step.events.every(event => typeof event === 'string')));
}

function validBuild(build) {
  if (typeof build?.sha !== 'string' || !build.diagnostics
    || !validRevision(build.config_revision) || !validRevision(build.attempt)
    || (build.failed_service != null && typeof build.failed_service !== 'string')
    || typeof build.diagnostics !== 'object' || Array.isArray(build.diagnostics)) return false;
  return Object.values(build.diagnostics).every(steps => Array.isArray(steps) && steps.every(validStep));
}

function validRevision(value) {
  return value == null || typeof value === 'string' || Number.isInteger(value);
}

export async function getBuilds(id) {
  const history = await authorizedRequest(`${PROJECTS_URL}${id}/builds/`);
  if (!Array.isArray(history?.builds) || !history.builds.every(validBuild)
    || !validRevision(history.config_revision)
    || (history.sha != null && typeof history.sha !== 'string')) throw invalidResponse();
  return history;
}

export function startBuild(id, history) {
  // По этому снимку сервер проверит, что за время просмотра истории сборка не устарела.
  const { observed_revision, config_revision, last_build_id } = history;
  return authorizedRequest(`${PROJECTS_URL}${id}/builds/`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ observed_revision, config_revision, last_build_id }),
  });
}
