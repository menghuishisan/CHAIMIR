// useFormValidation 统一字段校验的展示范围,错误始终由当前输入计算,避免保留已修正的旧提示。

import { useCallback, useLayoutEffect, useRef, useState } from 'react'

export type FormErrors = Record<string, string | null>

interface ValidationVisibility {
  scope: string | number
  /** null表示已校验全部字段,数组表示仅校验过其中字段。 */
  fields: string[] | null
  focus: boolean
}

const invalid = '[aria-invalid="true"]'
const control = 'input:not([type=hidden]), select, textarea, button, a[href], [tabindex], [contenteditable="true"]'

function focusIfAvailable(target: HTMLElement) {
  if (target.matches(':disabled') || target.closest('[inert], [aria-disabled="true"], [aria-hidden="true"]')) return false
  if (!target.getClientRects().length || getComputedStyle(target).visibility !== 'visible') return false
  target.focus()
  return target.ownerDocument.activeElement === target
}

function focusFirstInvalid(region: HTMLElement) {
  const fields = region.querySelectorAll<HTMLElement>(invalid)
  for (const field of fields) {
    const targets = field.matches(control) ? [field] : field.querySelectorAll<HTMLElement>(control)
    for (const target of targets) {
      if (focusIfAvailable(target)) return
    }
  }
  for (const alert of region.querySelectorAll<HTMLElement>('[role="alert"][tabindex="-1"]')) {
    if (focusIfAvailable(alert)) return
  }
}

/** useFormValidation 按失焦/提交激活提示,关联字段每次渲染同步重算;check只包含纯校验规则。 */
export function useFormValidation(check: () => Partial<FormErrors>, scope: string | number = '') {
  const region = useRef<HTMLElement | null>(null)
  const validationRef = useCallback((element: HTMLElement | null) => { region.current = element }, [])
  const [visibility, setVisibility] = useState<ValidationVisibility>({ scope, fields: [], focus: false })
  let currentVisibility = visibility
  // 切换表单或步骤时立即清除展示范围,返回旧步骤也不会复活先前错误。
  if (visibility.scope !== scope) {
    currentVisibility = { scope, fields: [], focus: false }
    setVisibility(currentVisibility)
  }

  const current = check()
  const errors: FormErrors = Object.fromEntries(
    (currentVisibility.fields ?? Object.keys(current)).map((key) => [key, current[key] ?? null]),
  )

  useLayoutEffect(() => {
    if (visibility.scope === scope && visibility.focus && region.current) focusFirstInvalid(region.current)
  }, [scope, visibility])

  const checkFields = useCallback((fields: string[] | undefined, moveFocus: boolean): boolean => {
    const next = check()
    const valid = (fields ?? Object.keys(next)).every((key) => next[key] == null)
    setVisibility((previous) => {
      const previousFields = previous.scope === scope ? previous.fields : []
      return {
        scope,
        fields: fields === undefined || previousFields === null
          ? null
          : [...new Set([...previousFields, ...fields])],
        focus: moveFocus && !valid,
      }
    })
    return valid
  }, [check, scope])

  const validate = useCallback((fields: string[]) => checkFields(fields, false), [checkFields])
  const validateSubmit = useCallback((fields?: string[]) => checkFields(fields, true), [checkFields])

  /** reset 在提交成功清空输入等场景恢复尚未参与校验的展示状态。 */
  const reset = useCallback(() => setVisibility({ scope, fields: [], focus: false }), [scope])

  return { errors, validate, validateSubmit, validationRef, reset }
}
