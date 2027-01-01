export const maxServices = 2;
const maxRoutes = 16;

export const initialServices = [
  { id: 0, name: 'frontend', dockerfile: 'frontend/Dockerfile', port: '80', route: '/' },
  { id: 1, name: 'backend', dockerfile: 'backend/Dockerfile', port: '8000', route: '/api' },
];

function hasControlCharacters(value) {
  return Array.from(value).some(char => char < ' ' || char === '\x7f');
}

function validPath(path) {
  return !path.startsWith('/') && !path.split('/').includes('..') && !/[\\:]/.test(path) && !hasControlCharacters(path);
}

function routePrefix(path) {
  if (!/^\/(?:[a-zA-Z0-9._~!$&'()*+,;=:@/-]|%[0-9a-fA-F]{2})*$/.test(path)
    || path.length > 1024 || path.includes('//') || /%2f/i.test(path)) return null;

  // Как в Engine, сравниваем байты префикса, а отправляем исходный путь.
  const decoded = path.replace(/%([0-9a-f]{2})/gi, (_, hex) => String.fromCharCode(parseInt(hex, 16)));
  if (decoded.includes('\\') || hasControlCharacters(decoded)
    || decoded.split('/').some(part => part === '.' || part === '..')) return null;
  return decoded.replace(/\/$/, '');
}

export function readServices(fields, rows) {
  const services = {};
  const prefixes = new Set();
  for (const { id } of rows) {
    const key = `service_${id}`;
    const invalid = (field, message, index) => new Error(message, { cause: { rowId: id, field, index } });
    const name = fields.get(`${key}_name`).trim();
    if (!/^[a-z](?:[a-z0-9-]{0,61}[a-z0-9])?$/.test(name)) {
      throw invalid('name', 'Используйте строчные латинские буквы, цифры и дефисы. Начните с буквы и завершите буквой или цифрой.');
    }
    if (['postgresql', 'kubernetes', 'localhost'].includes(name)) {
      throw invalid('name', 'Это имя зарезервировано. Выберите другое.');
    }
    if (Object.hasOwn(services, name)) {
      throw invalid('name', 'Имена сервисов должны быть уникальными.');
    }

    const dockerfile = fields.get(`${key}_dockerfile`).trim();
    const context = fields.get(`${key}_context`).trim();
    if (!validPath(dockerfile) || !dockerfile.split('/').some(part => part && part !== '.')) {
      throw invalid('dockerfile', 'Укажите относительный путь к Dockerfile в репозитории.');
    }
    if (!validPath(context)) {
      throw invalid('context', 'Укажите относительный путь к каталогу сборки.');
    }
    const value = fields.get(`${key}_port`);
    const port = value ? Number(value) : null;
    if (port !== null && (!Number.isInteger(port) || port < 1 || port > 65535)) {
      throw invalid('port', 'Введите целое число от 1 до 65535 или оставьте поле пустым.');
    }
    const routes = fields.getAll(`${key}_route`).map((raw, index) => {
      const route = raw.trim();
      const prefix = routePrefix(route);
      if (prefix === null) {
        throw invalid('route', 'Укажите путь от / без пустых сегментов, запроса и фрагмента.', index);
      }
      if (prefixes.has(prefix)) {
        throw invalid('route', 'Такой маршрут уже есть в проекте.', index);
      }
      if (prefixes.size >= maxRoutes) {
        throw invalid('route', `В проекте допустимо не более ${maxRoutes} маршрутов.`, index);
      }
      prefixes.add(prefix);
      return route;
    });
    services[name] = {
      dockerfile,
      ...(context && { context }),
      port,
      routes,
      database_access: fields.has(`${key}_database_access`),
    };
  }
  return services;
}
