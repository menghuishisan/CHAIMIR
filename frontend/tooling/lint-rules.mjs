import { getStaticValue } from '@eslint-community/eslint-utils'

const meaningful = (child) => child.type === 'JSXText' ? !!child.value.trim()
  : child.type !== 'JSXExpressionContainer' || child.expression.type !== 'JSXEmptyExpression'

const legacyDom = new Map([
  ['react-dom', new Set(['flushSync', 'hydrate', 'render', 'useFormState'])],
])

export default {
  meta: { name: 'chaimir' },
  rules: {
    'iframe-sandbox': {
      create(context) {
        return {
          JSXOpeningElement(node) {
            if (node.name.type !== 'JSXIdentifier' || node.name.name !== 'iframe') return
            let sandbox
            const scope = context.sourceCode.getScope(node)
            for (const attr of node.attributes) {
              if (attr.type === 'JSXSpreadAttribute') {
                const props = getStaticValue(attr.argument, scope)?.value
                // An unresolved spread cannot prove that a known unsafe sandbox was replaced.
                if (props != null && Object.hasOwn(props, 'sandbox')) sandbox = props.sandbox
              } else if (attr.name.name === 'sandbox') {
                const value = attr.value
                const evaluated = value && getStaticValue(value.type === 'JSXExpressionContainer' ? value.expression : value, scope)
                sandbox = evaluated?.value
              }
            }
            if (typeof sandbox === 'string') {
              const flags = new Set(sandbox.split(/\s+/))
              if (flags.has('allow-scripts') && flags.has('allow-same-origin')) {
                context.report({ node, message: 'Do not combine allow-scripts and allow-same-origin in iframe sandbox.' })
              }
            }
          },
        }
      },
    },
    'design-values': {
      create(context) {
        function check(node, value) {
          if (typeof value !== 'string') return
          if (/#[0-9a-f]{3,8}/i.test(value)) {
            context.report({ node, message: 'Use a CSS color token instead of a raw hex value.' })
          }
          if (/-\[(?:[0-9.#]|rgb|hsl|var\()/.test(value)) {
            context.report({ node, message: 'Declare a theme token instead of a Tailwind arbitrary value.' })
          }
        }
        return { Literal: (node) => check(node, node.value), TemplateElement: (node) => check(node, node.value.raw) }
      },
    },
    'jsx-children': {
      create(context) {
        return {
          JSXElement(node) {
            if (!node.children.some(meaningful)) return
            const prop = node.openingElement.attributes.find((attr) =>
              attr.type === 'JSXAttribute' && attr.name.name === 'children',
            )
            if (prop) context.report({ node: prop, message: 'Pass children either as a prop or as JSX children, not both.' })
          },
        }
      },
    },
    'jsx-text': {
      create(context) {
        function check({ children }) {
          for (const [index, node] of children.entries()) {
            if (node.type !== 'JSXText') continue
            const next = children[index + 1]
            if (node.raw.endsWith('$') && next?.type === 'JSXExpressionContainer'
                && (node.value.trim() !== '$' || children.some((child) => child !== node && child !== next && meaningful(child)))) {
              context.report({ node, message: 'Remove the leaked template delimiter from JSX text.' })
            }
            if (/^;+[ \t]*(?:\r\n|\r|\n)/.test(node.raw) ||
                (!next && /^;+[ \t]*$/.test(node.raw) && children[index - 1]?.type.startsWith('JSX') &&
                  children[index - 1].type !== 'JSXText')) {
              context.report({ node, message: 'Remove the leaked semicolon from JSX text.' })
            }
          }
        }
        return { JSXElement: check, JSXFragment: check }
      },
    },
    'legacy-react-dom': {
      create(context) {
        function restricted(node, source, name) {
          if (legacyDom.get(source)?.has(name)) {
            context.report({ node, message: `Do not use ${source}.${name}; use the current React API.` })
          }
        }
        return {
          ImportDeclaration(node) {
            for (const specifier of node.specifiers) {
              if (specifier.type === 'ImportSpecifier') {
                restricted(specifier, node.source.value, specifier.imported.name ?? specifier.imported.value)
              }
            }
          },
          MemberExpression(node) {
            if (node.object.type !== 'Identifier') return
            const name = node.computed ? node.property.value : node.property.name
            if (!legacyDom.get('react-dom').has(name)) return
            for (let scope = context.sourceCode.getScope(node); scope; scope = scope.upper) {
              const binding = scope.set.get(node.object.name)
              if (!binding) continue
              const imported = binding.defs.find(({ type }) => type === 'ImportBinding')
              restricted(node, imported?.parent?.source.value, name)
              break
            }
          },
        }
      },
    },
  },
}
