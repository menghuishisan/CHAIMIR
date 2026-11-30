// eslint.config 文件定义前端工作区共享的 TypeScript/React 静态检查规则。

const js = require('@eslint/js')
const tsParser = require('@typescript-eslint/parser')
const tsPlugin = require('@typescript-eslint/eslint-plugin')
const globals = require('globals')
const reactPlugin = require('eslint-plugin-react')
const reactHooksPlugin = require('eslint-plugin-react-hooks')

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

module.exports = [
  {
    ignores: [
      '**/dist/**',
      '**/build/**',
      '**/node_modules/**',
      'packages/sim-sdk/src/protocol.generated.ts',
      '**/*.config.js',
      '**/*.config.ts',
    ],
  },
  js.configs.recommended,
  {
    files: ['**/*.{js,cjs,mjs}'],
    languageOptions: {
      globals: {
        ...globals.browser,
        ...globals.node,
      },
    },
  },
  {
    files: ['**/*.{ts,tsx}'],
    languageOptions: {
      parser: tsParser,
      parserOptions: {
        ecmaVersion: 2020,
        sourceType: 'module',
        ecmaFeatures: {
          jsx: true,
        },
      },
      globals: {
        ...globals.browser,
        ...globals.node,
      },
    },
    plugins: {
      '@typescript-eslint': tsPlugin,
      react: reactPlugin,
      'react-hooks': reactHooksPlugin,
    },
    settings: {
      react: {
        version: '19.2',
      },
    },
    rules: {
      ...reactPlugin.configs.recommended.rules,
      ...tsPlugin.configs.recommended.rules,
      'no-undef': 'off',
      'react/react-in-jsx-scope': 'off',
      'react/prop-types': 'off',
      'react-hooks/rules-of-hooks': 'error',
      'react-hooks/exhaustive-deps': 'warn',
      // React 19.2:派生状态不得在 Effect 中同步写回，强制把数据流收敛到事件处理或渲染计算。
      'react-hooks/set-state-in-effect': 'error',
      '@typescript-eslint/no-explicit-any': 'warn',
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
    files: ['apps/web/src/features/**/*.{ts,tsx}'],
    rules: {
      'no-restricted-imports': ['error', {
        patterns: [{
          regex: '(?:^|/)(?:utils/urlQuery|hooks/useUrlPage)(?:\\.ts)?$',
          message: 'Use useUrlState, usePagedResource, or useClientPagination for list URL state.',
        }],
      }],
    },
  },
]
