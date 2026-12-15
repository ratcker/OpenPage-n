export default function BrandMark() {
  return (
    <span className="brand">
      <svg viewBox="0 0 64 64" width="29" height="28" aria-hidden="true">
        <path fill="var(--mark-frame)" d="M8 16q0-8 8-8h8v9h-7v30h30V17h-7V8h8q8 0 8 8v32q0 8-8 8H16q-8 0-8-8Z" />
        <path fill="var(--art-mark)" d="M23 23h18v18H23Z" />
      </svg>
      <span>ОпенПейч</span>
    </span>
  );
}
