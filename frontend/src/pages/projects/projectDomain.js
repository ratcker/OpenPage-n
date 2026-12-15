import { toASCII, toUnicode } from 'punycode/punycode.es6.js';

function displayDomain(domain) {
  try {
    return toUnicode(domain);
  } catch {
    return domain;
  }
}

export function projectAddress(hostname, defaultScheme = '') {
  const domain = displayDomain(hostname);
  const port = import.meta.env.VITE_PROJECTS_HTTP_PORT;
  if (import.meta.env.DEV && hostname.endsWith('.localhost') && port) {
    return `http://${domain}:${port}`;
  }
  return `${defaultScheme}${domain}`;
}

export function previewAddress(subdomain, baseDomain) {
  if (!baseDomain) return '';
  const label = displayDomain(subdomain.trim().normalize('NFKC').toLowerCase());
  if (!/^[\p{L}\p{N}\p{M}-]+$/u.test(label) || label.startsWith('xn--') || label.startsWith('-') || label.endsWith('-')) {
    return '';
  }
  const encoded = toASCII(label);
  if (encoded.length > 63 || encoded.length + 1 + baseDomain.length > 253) return '';
  return projectAddress(`${label}.${baseDomain}`, 'https://');
}
