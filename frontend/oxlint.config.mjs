import { defineConfig } from 'oxlint'

const webSource = 'apps/web/src/**/*.{ts,tsx}'
const ui = 'packages/ui/src'
const owners = [
  {
    files: ['apps/web/src/features/notify/NotificationInboxProvider.tsx'],
    properties: ['getUnreadCount', 'markAllAsRead', 'markAsRead', 'deleteNotification'],
    message: 'Use the notification inbox owner to keep the unread count and message views in sync.',
  },
  {
    files: ['apps/web/src/hooks/useEventSubscription.ts', 'apps/web/src/app/transport.test.ts'],
    properties: ['eventWebSocketUrl'],
    message: 'Use useEventSubscription to subscribe to M10 topics.',
  },
  {
    files: ['apps/web/src/hooks/useTicketedWebSocket.ts'],
    properties: ['webSocketTicketProvider'],
    message: 'Use useTicketedWebSocket to manage path-bound tickets and connection lifetime.',
  },
  {
    files: [],
    properties: ['issueWebSocketTicket'],
    message: 'Use useTicketedWebSocket instead of issuing WebSocket tickets in the app.',
  },
]

const chart = { regex: '^recharts(?:/|$)', message: 'Use the shared chart components.' }
const radix = { regex: '^(?:radix-ui(?:/|$)|@radix-ui/)', message: 'Use the design system components.' }
const deepRadix = { regex: '^(?:radix-ui/|@radix-ui/)', message: 'Import the named primitive from radix-ui.' }
const listURL = {
  regex: '(?:^|/)(?:utils/urlQuery|hooks/useUrlPage)(?:\\.ts)?$',
  message: 'Use useUrlState, usePagedResource, or useClientPagination for list URL state.',
}
const featureImports = {
  regex: '^(?:\\.\\./)+features(?:/|$)',
  message: 'Assemble feature components at the route boundary; reusable app layers must not import features.',
}
const restrictedImports = (...patterns) => ['error', { patterns }]
const restrictedProperties = (allowed) => ['error', ...owners.flatMap(({ files, properties, message }) =>
  files === allowed ? [] : properties.map((property) => ({ property, message })),
)]

export default defineConfig({
  plugins: ['typescript', 'react'],
  jsPlugins: ['./tooling/lint-rules.mjs'],
  env: { browser: true, node: true },
  ignorePatterns: ['**/node_modules/**', '**/dist/**', '**/build/**', 'packages/sim-sdk/src/protocol.generated.ts'],
  options: { maxWarnings: 0, reportUnusedDisableDirectives: 'error', respectEslintDisableDirectives: false },
  categories: { correctness: 'error' },
  rules: {
    'no-case-declarations': 'error',
    'no-empty': 'error',
    'no-fallthrough': 'error',
    'no-prototype-builtins': 'error',
    'no-redeclare': 'error',
    'no-regex-spaces': 'error',
    'no-unexpected-multiline': 'error',
    'no-useless-assignment': 'error',
    'preserve-caught-error': 'error',
    'no-unused-vars': ['error', { argsIgnorePattern: '^_' }],
    'typescript/ban-ts-comment': 'error',
    'typescript/no-explicit-any': 'error',
    'no-restricted-imports': restrictedImports(chart, radix),
    'react/rules-of-hooks': 'error',
    'react/exhaustive-deps': 'warn',
    'react/set-state-in-effect': 'error',
    'react/set-state-in-render': 'error',
    'react/jsx-key': ['error', { checkFragmentShorthand: true, checkKeyMustBeforeSpread: true }],
    'react/no-danger': 'warn',
    'react/no-danger-with-children': 'error',
    'react/no-find-dom-node': 'error',
    'react/no-render-return-value': 'error',
    'react/void-dom-elements-no-children': 'error',
    'react/no-children-prop': 'warn',
    'react/jsx-no-comment-textnodes': 'warn',
    'react/no-namespace': 'error',
    'react/jsx-no-script-url': 'warn',
    'chaimir/iframe-sandbox': 'warn',
    // The app is not built with React Compiler.
    'react/purity': 'off',
    'react/preserve-manual-memoization': 'off',
    'react/immutability': 'off',
    'react/refs': 'off',
    'react/use-memo': 'off',
    'react/error-boundaries': 'off',
    'react/globals': 'off',
    'react/incompatible-library': 'off',
    'react/static-components': 'off',
    'react/unsupported-syntax': 'off',
  },
  overrides: [
    {
      files: ['**/*.{ts,tsx}'],
      rules: {
        'chaimir/design-values': 'error',
        'no-var': 'error',
        'prefer-const': 'error',
        'prefer-rest-params': 'error',
        'prefer-spread': 'error',
        'no-array-constructor': 'error',
        'typescript/no-empty-object-type': 'error',
        'typescript/no-namespace': 'error',
        'typescript/no-require-imports': 'error',
        'typescript/no-unnecessary-type-constraint': 'error',
        'typescript/no-unsafe-function-type': 'error',
      },
    },
    {
      files: ['**/*.{js,cjs,mjs}'],
      rules: { 'no-undef': 'error' },
    },
    {
      files: ['**/*.tsx'],
      rules: { 'chaimir/jsx-children': 'error', 'chaimir/jsx-text': 'warn', 'chaimir/legacy-react-dom': 'error' },
    },
    {
      files: [webSource],
      rules: {
        'no-restricted-properties': restrictedProperties(),
        'no-restricted-globals': ['error', {
          globals: [{ name: 'WebSocket', message: 'Use useTicketedWebSocket.' }],
          checkGlobalObject: true,
        }],
      },
    },
    ...owners.filter(({ files }) => files.length).map(({ files }) => ({
      files,
      rules: { 'no-restricted-properties': restrictedProperties(files) },
    })),
    {
      files: ['apps/web/src/hooks/ticketedWebSocket.ts'],
      rules: { 'no-restricted-globals': 'off' },
    },
    { files: [`${ui}/charts/**/*.{ts,tsx}`], rules: { 'no-restricted-imports': restrictedImports(radix) } },
    { files: [`${ui}/components/**/*.{ts,tsx}`], rules: { 'no-restricted-imports': restrictedImports(chart, deepRadix) } },
    {
      files: ['apps/web/src/{components,hooks,layouts,utils}/**/*.{ts,tsx}'],
      rules: { 'no-restricted-imports': restrictedImports(chart, radix, featureImports) },
    },
    {
      files: ['apps/web/src/features/**/*.{ts,tsx}'],
      rules: { 'no-restricted-imports': restrictedImports(chart, radix, listURL) },
    },
  ],
})
