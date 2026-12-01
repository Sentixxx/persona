// A stylesheet's page color tokens, built by page-tokens.ts (the Vite plugin beside vite.config.ts).
declare module "*.css?page-tokens" {
  const tokens: import("../page-tokens").PageTokens;
  export default tokens;
}
