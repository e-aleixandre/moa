// Optical-size glyphs for the provider index and the compact picker.
const colors = {
  anthropic: "#efa88d",
  openai: "#b9b8ff",
  antigravity: "#84b9ff",
  opencode: "#83d6be",
  meta: "#90bafa",
  xai: "#e5e9f2",
};
const range = (n) => Array.from({ length: n }, (_, i) => i);
export function Brand({ p, size = 21, ink, label }) {
  return (
    <svg
      class="brand"
      aria-hidden="true"
      width={size}
      height={size}
      viewBox="0 0 24 24"
      style={{ color: ink || colors[p] || "#b5baff" }}
      fill="currentColor"
    >
      {!colors[p] && (
        <text x="12" y="12" text-anchor="middle" dominant-baseline="central" font-size="15" font-weight="700">
          {(label || p || "?").charAt(0).toUpperCase()}
        </text>
      )}
      {p === "openai" && (
        <g fill="none" stroke="currentColor" stroke-linejoin="round" stroke-width="1.7">
          {range(6).map((i) => (
            <path key={i} transform={`rotate(${i * 60} 12 12)`} d="M8.1 14.25V6.8a5.46 5.46 0 0 1 10.14-2.57" />
          ))}
        </g>
      )}
      {p === "anthropic" && (
        <path d="M.6 20.25 7.15 3.8h4.5l6.58 16.45h-4.1l-1.34-3.45H5.96l-1.33 3.45zm6.68-6.92h4.17L9.34 7.94zM13 3.8h4.04l6.57 16.45h-4.02z" />
      )}
      {p === "opencode" && (
        <>
          <path d="M3 2h18v20H3zm4.5 4.5v11h9v-11z" fill-rule="evenodd" />
          <path d="M7.5 10h6v7.5h-6z" opacity=".55" />
        </>
      )}
      {p === "antigravity" && (
        <path d="M1 18.3C6.35 16.6 6.62 3.8 12 3.8s5.65 12.8 11 14.5l-.53 1.8C15.85 19.9 15.43 12 12 12s-3.85 7.9-10.47 8.1z" />
      )}
      {p === "xai" && (
        <path d="M2 21.4 16.65 2.7h4.85L6.8 21.4zM2 6.2h4.8l3.13 4-2.41 3.08zm11.4 10.1 2.42-3.1 4.04 5.12v3.08h-2.44zm4.51-5.68 3.73-4.77V21.4h-1.42l-2.31-2.86z" />
      )}
      {p === "meta" && (
        <path
          d="M12.15 10.5C9.1 5.82 7.65 5.3 6.55 5.3 3.57 5.3 1.2 11.5 1.2 15.05c0 2.49 1.24 3.8 3.23 3.8 4 0 8.1-13.55 12.6-13.55 3.67 0 5.77 6.2 5.77 9.75 0 2.49-1.42 3.8-3.42 3.8-2.7 0-5.7-6.2-7.23-8.35Z"
          fill="none"
          stroke="currentColor"
          stroke-width="2.6"
        />
      )}
    </svg>
  );
}
const inks = {
  Neon: "#8bcaff",
  Carbon: "#a1b5d7",
  Hydrogen: "#75dcde",
  Sol: "#b5baff",
  Astra: "#c7acfa",
  Luna: "#a7c9fb",
  Grok: "#dce3f0",
  Fable: "#fab391",
  Opus: "#f1ab91",
  Sonnet: "#edad91",
  Muse: "#91acf8",
  Terra: "#94e2d5",
};
export const ink = (m) => inks[m.codename] || colors[m.provider] || "#b5baff";
// One small line engraving per model family, rather than a grid of tiles.
export function Print({ m, size = 31 }) {
  const name = m.codename;
  if (
    ![
      "Neon",
      "Sol",
      "Astra",
      "Grok",
      "Fable",
      "Opus",
      "Sonnet",
      "Luna",
      "Terra",
      "Muse",
      "Carbon",
      "Hydrogen",
    ].includes(name)
  )
    return <Brand p={m.provider} label={m.providerName} size={size * 0.78} />;
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 36 36"
      aria-hidden="true"
      class="print"
      stroke="currentColor"
      stroke-width="1.65"
      fill="none"
      stroke-linecap="round"
      stroke-linejoin="round"
      style={{ color: ink(m) }}
    >
      {["Neon", "Carbon", "Hydrogen"].includes(name) && (
        <g transform="rotate(-34 18 18)">
          {range(5).map((i) => (
            <ellipse
              key={i}
              cx={12 + i * 3}
              cy={18}
              rx="8.1"
              ry="14.6"
              stroke={["#84daff", "#83c9ff", "#80baff", "#889dff", "#b1a1ff"][i]}
              stroke-width="1.48"
            />
          ))}
        </g>
      )}
      {name === "Sol" &&
        range(24).map((i) => (
          <path
            key={i}
            transform={`rotate(${15 * i} 18 18)`}
            d={`M18 ${i % 2 ? 4.65 : 2.4}V${i % 2 ? 10.3 : 11.5}`}
            stroke-width="1.82"
          />
        ))}
      {name === "Astra" &&
        range(2).map((i) => (
          <path
            key={i}
            transform={`rotate(${i * 45} 18 18)`}
            d="M18 1.9Q19.1 16.9 34.1 18Q19.1 19.1 18 34.1Q16.9 19.1 1.9 18Q16.9 16.9 18 1.9Z"
            stroke-width="1.7"
          />
        ))}
      {name === "Grok" && (
        <g transform="rotate(-43 18 18)">
          {range(9).map((i) => {
            let y = (i - 4) * 3.35,
              x = Math.sqrt(14.55 ** 2 - y * y);
            return (
              <path
                key={i}
                d={`M${18 - x} ${18 + y}h${2 * x}`}
                stroke-width={i === 4 ? 0 : 1.75}
                opacity={i === 4 ? 0 : 1}
              />
            );
          })}
          <path d="M.7 18h34.6" stroke-width="2" />
        </g>
      )}
      {["Fable", "Sonnet", "Opus"].includes(name) && (
        <g>
          {range(5).map((i) => (
            <path
              key={i}
              d={`M18 31.7Q${15 - i * 1.6} ${24.3 + i * 0.93} ${3.8 + i * 2.85} ${24.1 - 1.36 * i}V${9.8 - i * 1.63}Q17.85 9.5 18 18Q18.15 9.5 ${32.2 - i * 2.85} ${9.8 - i * 1.63}V${24.1 - 1.36 * i}Q${21 + i * 1.6} ${24.3 + i * 0.93} 18 31.7Z`}
              stroke-width="1.35"
            />
          ))}
        </g>
      )}
      {["Luna", "Terra", "Muse"].includes(name) &&
        range(5).map((i) => (
          <ellipse key={i} cx="18" cy="18" rx={14.5} ry={5.5} transform={`rotate(${i * 36} 18 18)`} />
        ))}
    </svg>
  );
}
