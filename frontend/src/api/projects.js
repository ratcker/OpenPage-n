import { authorizedRequest } from './client.js';

const PROJECTS_URL = '/api/projects/';

export async function getProjects() {
  const projects = await authorizedRequest(PROJECTS_URL);
  if (!Array.isArray(projects)) throw new Error('Не удалось получить список проектов.');
  return projects;
}

export function createProject(data) {
  return authorizedRequest(PROJECTS_URL, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(data),
  });
}
