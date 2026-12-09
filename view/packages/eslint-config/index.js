const js = require("@eslint/js");
const tsPlugin = require("@typescript-eslint/eslint-plugin");
const tsParser = require("@typescript-eslint/parser");
const prettierPlugin = require("eslint-plugin-prettier");
const prettierConfig = require("eslint-config-prettier");
const unicornPlugin = require("eslint-plugin-unicorn");
const unusedImportsPlugin = require("eslint-plugin-unused-imports");
const simpleImportSortPlugin = require("eslint-plugin-simple-import-sort");
const storybookPlugin = require("eslint-plugin-storybook");
const reactCompilerPlugin = require("eslint-plugin-react-compiler");
const globals = require("globals");

module.exports = [
  js.configs.recommended,
  prettierConfig,
  {
    ignores: [
      "**/node_modules/**",
      "**/dist/**",
      "**/build/**",
      "**/.expo/**",
      "**/coverage/**",
      "**/.turbo/**",
      "**/android/**",
      "**/ios/**",
      "**/web-build/**",
      "**/.next/**",
      "**/.vscode/**",
      "**/generated/**",
      "**/*.generated.*",
      "**/*-worker-code.ts",
      "**/.eslintrc.js",
    ],
  },
  {
    files: ["**/*.{js,jsx,ts,tsx,mts}"],
    languageOptions: {
      parser: tsParser,
      parserOptions: {
        ecmaVersion: "latest",
        sourceType: "module",
        ecmaFeatures: {
          jsx: true,
        },
      },
      globals: {
        ...globals.browser,
        ...globals.node,
        ...globals.es2021,
        __DEV__: "readonly",
        Deno: "readonly",
      },
    },
    plugins: {
      "@typescript-eslint": tsPlugin,
      prettier: prettierPlugin,
      unicorn: unicornPlugin,
      "unused-imports": unusedImportsPlugin,
      "simple-import-sort": simpleImportSortPlugin,
      "react-compiler": reactCompilerPlugin,
    },
    rules: {
      "prettier/prettier": [
        "warn",
        {},
        {
          usePrettierrc: true,
        },
      ],
      "@typescript-eslint/no-explicit-any": "off",
      "@typescript-eslint/consistent-type-imports": [
        "warn",
        {
          prefer: "type-imports",
          fixStyle: "inline-type-imports",
          disallowTypeAnnotations: true,
        },
      ],
      "no-unused-vars": "off",
      "@typescript-eslint/no-unused-vars": "error",
      "unused-imports/no-unused-imports": "error",
      "simple-import-sort/imports": "error",
      "simple-import-sort/exports": "error",
      "unicorn/filename-case": [
        "error",
        {
          case: "kebabCase",
          ignore: ["/android", "\\.config\\."],
        },
      ],
      "no-console": "off",
      "react-compiler/react-compiler": "error",
      "no-redeclare": ["error", { builtinGlobals: false }],
      "no-case-declarations": "off",
    },
  },
  {
    files: ["**/*.{ts,tsx,mts}"],
    ignores: ["**/vitest.config.ts", "**/__mocks__/**"],
    languageOptions: {
      parserOptions: {
        projectService: true,
      },
    },
    rules: {
      "@typescript-eslint/switch-exhaustiveness-check": [
        "error",
        { considerDefaultExhaustiveForUnions: true },
      ],
      "@typescript-eslint/no-floating-promises": "error",
      "@typescript-eslint/no-misused-promises": [
        "error",
        { checksVoidReturn: { attributes: false } },
      ],
      "@typescript-eslint/no-unsafe-assignment": "error",
      "@typescript-eslint/no-unsafe-return": "error",
      "@typescript-eslint/no-unnecessary-type-assertion": "error",
      "no-restricted-syntax": [
        "error",
        {
          selector:
            'TSAsExpression[typeAnnotation.typeName.name!="JsonValue"] > CallExpression.expression[callee.object.name="JSON"][callee.property.name="parse"]',
          message:
            "Check the parsed value before using it as a type. Cast to JsonValue only when any JSON is valid.",
        },
        {
          selector:
            'TSAsExpression[typeAnnotation.typeName.name!="JsonValue"] > AwaitExpression.expression > CallExpression.argument[callee.property.name="json"]',
          message:
            "Check the response body before using it as a type. Cast to JsonValue only when any JSON is valid.",
        },
      ],
    },
  },
  {
    files: ["**/__tests__/**/*.[jt]s?(x)", "**/?(*.)+(spec|test).[jt]s?(x)", "**/*.stories.tsx"],
    rules: {
      "@typescript-eslint/no-unsafe-assignment": "off",
      "@typescript-eslint/no-unsafe-return": "off",
    },
  },
  {
    files: ["**/__tests__/**/*.[jt]s?(x)", "**/?(*.)+(spec|test).[jt]s?(x)"],
    languageOptions: {
      globals: {
        ...globals.jest,
      },
    },
    rules: {
      "no-console": "off",
    },
  },
  {
    files: ["**/*.{jsx,tsx}"],
    languageOptions: {
      globals: {
        React: "readonly",
      },
    },
  },
  {
    files: ["**/*.{js,jsx,ts,tsx}"],
    ignores: ["**/*.stories.tsx", "**/storybook/**", "**/__mocks__/**"],
    rules: {
      "no-restricted-imports": [
        "error",
        {
          patterns: [
            {
              regex: "(^|/)(storybook|__mocks__)(/|$)|^@storybook/|\\.stories(\\.tsx)?$",
              message: "App code must not import stories, mocks or Storybook code.",
            },
          ],
        },
      ],
    },
  },
  {
    files: ["**/*.test.ts"],
    rules: {
      "no-restricted-imports": [
        "error",
        {
          patterns: [
            {
              regex:
                "(^|/)(storybook(?!/entities$)|__mocks__)(/|$)|^@storybook/|\\.stories(\\.tsx)?$",
              message: "Tests may import only the story fixtures in storybook/entities.",
            },
          ],
        },
      ],
    },
  },
  ...storybookPlugin.configs["flat/recommended"],
  {
    files: ["**/*.stories.tsx"],
    rules: {
      "storybook/hierarchy-separator": "error",
      "storybook/no-redundant-story-name": "error",
      "storybook/prefer-pascal-case": "error",
    },
  },
];
