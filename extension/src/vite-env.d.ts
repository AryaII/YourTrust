/// <reference types="vite/client" />

interface ImportMetaEnv {
  /** Origin of the API (paths in the contract carry `/api/v1`). Default: the Prism mock of `make mock`. */
  readonly VITE_API_BASE_URL?: string;
  /** Origin of the website, for 「打开说法详情页」, 「发起核实」 and 「注册」. */
  readonly VITE_WEB_BASE_URL?: string;
}

interface ImportMeta {
  readonly env: ImportMetaEnv;
}
