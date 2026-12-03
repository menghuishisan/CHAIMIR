import react from '@eslint-react/eslint-plugin'
import js from '@eslint/js'
import { defineConfig, globalIgnores } from 'eslint/config'
import reactHooks from 'eslint-plugin-react-hooks'
import globals from 'globals'
import tseslint from 'typescript-eslint'

const webOwners = [
  {
    allowed: ['apps/web/src/features/notify/NotificationInboxProvider.tsx'],
    properties: ['getUnreadCount', 'markAllAsRead', 'markAsRead', 'deleteNotification'],
    message: 'Use the notification inbox owner to keep the unread count and message views in sync.',
  },
  {
    allowed: [
      'apps/web/src/features/notify/useEventSubscription.ts',
      'apps/web/src/app/transport.test.ts',
    ],
    properties: ['eventWebSocketUrl'],
    message: 'Use useEventSubscription to subscribe to M10 topics.',
  },
  {
    allowed: ['apps/web/src/hooks/useTicketedWebSocket.ts'],
    properties: ['webSocketTicketProvider'],
    message: 'Use useTicketedWebSocket to manage path-bound tickets and connection lifetime.',
  },
  {
    allowed: [],
    properties: ['issueWebSocketTicket'],
    message: 'Use useTicketedWebSocket instead of issuing WebSocket tickets in the app.',
  },
]

const chartImport = {
  regex: '^recharts(?:/|$)',
  message: 'Use the shared chart components so the chart and accessible data view stay consistent.',
}

const radixImport = {
  regex: '^(?:radix-ui(?:/|$)|@radix-ui/)',
  message: 'Use the design system components instead of importing Radix primitives here.',
}

export default defineConfig(
  globalIgnores([
    '**/dist/',
    '**/build/',
    'packages/sim-sdk/src/protocol.generated.ts',
  ]),
  {
    files: ['**/*.{js,cjs,mjs,ts,tsx}'],
    extends: [js.configs.recommended],
    languageOptions: {
      globals: {
        ...globals.browser,
        ...globals.node,
      },
    },
  },
  {
    files: ['**/*.{ts,tsx}'],
    extends: [tseslint.configs.recommended],
    plugins: { 'react-hooks': reactHooks },
    rules: {
      'react-hooks/rules-of-hooks': 'error',
      'react-hooks/exhaustive-deps': 'warn',
      'react-hooks/set-state-in-effect': 'error',
      'react-hooks/set-state-in-render': 'error',
      '@typescript-eslint/no-unused-vars': ['error', { argsIgnorePattern: '^_' }],

      // FE-1:禁止裸 hex 颜色,颜色必须来自 CSS 变量令牌。
      'no-restricted-syntax': [
        'error',
        {
          selector: 'Literal[value=/#[0-9a-fA-F]{3,8}/]',
          message: 'FE-1 违规:禁止裸 hex 颜色,必须使用 CSS 变量令牌(如 var(--color-primary))',
        },
        {
          selector: 'TemplateElement[value.raw=/#[0-9a-fA-F]{3,8}/]',
          message: 'FE-1 违规:禁止裸 hex 颜色,必须使用 CSS 变量令牌',
        },

        // data-[state=...] 等字母开头的变体不会命中该规则。
        {
          selector: 'Literal[value=/-\\[(?:[0-9.#]|rgb|hsl|var\\()/]',
          message: 'FE-1 违规:禁止 Tailwind 任意值语法;尺寸和颜色必须先登记为主题令牌',
        },
        {
          selector: 'TemplateElement[value.raw=/-\\[(?:[0-9.#]|rgb|hsl|var\\()/]',
          message: 'FE-1 违规:禁止 Tailwind 任意值语法;先登记令牌再使用主题工具类',
        },
      ],
    },
  },
  {
    files: ['**/*.tsx'],
    extends: [react.configs.jsx, react.configs.dom],
    rules: { '@eslint-react/no-missing-key': 'error' },
  },
  ...[[], ...webOwners.flatMap(({ allowed }) => allowed.length ? [allowed] : [])].map((allowed) => ({
    files: allowed.length ? allowed : ['apps/web/src/**/*.{ts,tsx}'],
    ...(allowed.length ? {} : { ignores: webOwners.flatMap((owner) => owner.allowed) }),
    rules: {
      'no-restricted-properties': [
        'error',
        ...webOwners.filter((owner) => owner.allowed !== allowed).flatMap(({ properties, message }) =>
          properties.map((property) => ({ property, message }))
        ),
      ],
    },
  })),
  {
    files: ['apps/web/src/**/*.{ts,tsx}'],
    ignores: ['apps/web/src/hooks/ticketedWebSocket.ts'],
    rules: {
      'no-restricted-globals': ['error', {
        globals: [{ name: 'WebSocket', message: 'Use useTicketedWebSocket.' }],
        checkGlobalObject: true,
      }],
    },
  },
  {
    files: ['{apps,packages}/**/*.{ts,tsx}'],
    ignores: ['packages/ui/src/{charts,components}/**', 'apps/web/src/features/**'],
    rules: {
      'no-restricted-imports': ['error', { patterns: [chartImport, radixImport] }],
    },
  },
  {
    files: ['packages/ui/src/charts/**/*.{ts,tsx}'],
    rules: {
      'no-restricted-imports': ['error', { patterns: [radixImport] }],
    },
  },
  {
    files: ['packages/ui/src/components/**/*.{ts,tsx}'],
    rules: {
      'no-restricted-imports': ['error', { patterns: [chartImport, {
        regex: '^(?:radix-ui/|@radix-ui/)',
        message: 'Import the named primitive from radix-ui.',
      }] }],
    },
  },
  {
    files: ['apps/web/src/features/**/*.{ts,tsx}'],
    rules: {
      'no-restricted-imports': ['error', {
        patterns: [chartImport, radixImport, {
          regex: '(?:^|/)(?:utils/urlQuery|hooks/useUrlPage)(?:\\.ts)?$',
          message: 'Use useUrlState, usePagedResource, or useClientPagination for list URL state.',
        }],
      }],
    },
  },
)
