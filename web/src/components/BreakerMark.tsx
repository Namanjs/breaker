export function BreakerMark({ size = 28 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      className="shrink-0"
    >
      <rect x="0.75" y="0.75" width="22.5" height="22.5" rx="6" fill="#16181d" stroke="#3f444e" strokeWidth="1.4" />
      <path d="M3.5 14.5H6.5M17.5 14.5H20.5" stroke="#9ca3af" strokeWidth="1.8" strokeLinecap="round" />
      <path d="M9.5 13.3L15.1 9.1" stroke="#ffffff" strokeWidth="2.35" strokeLinecap="round" />
      <circle cx="7.8" cy="14.5" r="2.3" fill="#22c55e" />
      <circle cx="16.2" cy="14.5" r="2.3" fill="#9ca3af" />
    </svg>
  );
}
