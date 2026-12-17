import { authorizedRequest, authorizedRequestWithHeaders } from './client.js';

const PROJECTS_URL = '/api/projects/';

export async function getProjects() {
  const { data: projects, headers } = await authorizedRequestWithHeaders(PROJECTS_URL);
  if (!Array.isArray(projects)) throw new Error('Не удалось получить список проектов.');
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

export function getBuilds(id) {
  return authorizedRequest(`${PROJECTS_URL}${id}/builds/`);
}

export function startBuild(id, history) {
  const { observed_revision, config_revision, last_build_id } = history;
  return authorizedRequest(`${PROJECTS_URL}${id}/builds/`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ observed_revision, config_revision, last_build_id }),
  });
}
