export default function InitialsAvatar({ name, className }) {
  const initials = (name ?? '')
    .trim()
    .split(/\s+/)
    .slice(0, 2)
    .map(part => Array.from(part)[0])
    .join('')
    .toUpperCase() || 'OP';

  return <span className={className} aria-hidden="true">{initials}</span>;
}
