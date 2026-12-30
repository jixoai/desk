// The one door to NSH-Solid-Glass for the Desk native app.
//
// `third_party/nsh-solid-glass` is a git submodule pinned to `sg-v1.6.0`;
// `src/sg/index.ts` is its public entry. Nothing else in `apps/fde2e-desk`
// may import `third_party/nsh-solid-glass/src/sg/**`: `scripts/solid-glass-imports.mjs`
// fails on a second door. Consumers also must not import `nsh/base` directly;
// every control comes from this barrel.
export * from "../../../../third_party/nsh-solid-glass/src/sg/index";
