// js_cols, a dependency of @ngageoint/simple-features-js, assigns the undeclared global js_cols.
// Metro runs it in sloppy mode, but Vite bundles it as strict ESM, where that assignment throws
// unless the global already exists.
Object.assign(globalThis, { js_cols: undefined });
