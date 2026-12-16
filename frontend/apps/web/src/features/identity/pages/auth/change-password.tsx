// ChangePasswordPage 强制改密拦截页:服务端标记 must_change_pwd 的账号
// 必须先完成改密才能进入功能区(RoleGuard 会把此类会话统一拦到本页)。
// 校验在 blur 就近进行;完成后跳转登录时暂存的角色入口。

import { AUTH_PATHS } from '../../../../utils/roleRouting'
import React, { useCallback, useId, useState } from 'react'
import { useNavigate } from 'react-router'
import { api } from '../../../../app/api'
import {
  clearLoginTokens,
  completeRequiredPasswordChange,
} from '../../../../utils/authSession'
import { errorDiagnostics, userFacingErrorMessage } from '../../../../utils/userFacingError'
import {
  confirmPasswordError,
  passwordRequiredError,
  passwordRuleError,
} from '../../authForm'
import { useFormValidation } from '../../../../hooks/useFormValidation'
import {
  AuthFormError,
  AuthFormBrand,
  AuthHeading,
  AuthQuietAction,
  AuthSubmit,
  AuthTextField,
  PasswordRuleChecklist,
} from '../../components/AuthUI'

/**
 * newPasswordError 校验新密码:强度规则之外,还要求与当前密码不同 ——
 * 强制改密的目的就是换掉已知的初始密码,原样重填等于没改。
 */
function newPasswordError(newPassword: string, oldPassword: string): string | null {
  const ruleError = passwordRuleError(newPassword, '新密码')
  if (ruleError) return ruleError
  return newPassword === oldPassword ? '新密码不能与当前密码相同' : null
}

/**
 * ChangePasswordPage 处理首次登录/重置后的强制改密。
 */
export default function ChangePasswordPage() {
  const navigate = useNavigate()
  const fieldId = useId()
  const [oldPassword, setOldPassword] = useState('')
  const [newPassword, setNewPassword] = useState('')
  const [confirmPassword, setConfirmPassword] = useState('')
  const { errors, validate, validateSubmit, validationRef } = useFormValidation(() => ({
    old: passwordRequiredError(oldPassword, '请输入当前密码'),
    new: newPasswordError(newPassword, oldPassword),
    confirm: confirmPasswordError(confirmPassword, newPassword, '新密码'),
  }))
  const [formError, setFormError] = useState<string | null>(null)
  const [submitting, setSubmitting] = useState(false)

  /** handleSubmit 提交改密;成功后进入登录时暂存的角色入口 */
  const handleSubmit = useCallback(
    async (event: React.FormEvent<HTMLFormElement>) => {
      event.preventDefault()
      if (!validateSubmit()) return

      setSubmitting(true)
      setFormError(null)
      try {
        const me = await api.identity.getMe()
        await api.identity.changePassword({ old_password: oldPassword, new_password: newPassword })
        navigate(completeRequiredPasswordChange(me.account.roles), { replace: true })
      } catch (changeError) {
        setFormError(userFacingErrorMessage(changeError, '密码修改失败,请检查当前密码后重试。'))
      } finally {
        setSubmitting(false)
      }
    },
    [navigate, newPassword, oldPassword, validateSubmit],
  )

  /** handleLogout 尽力吊销服务端会话,并始终清除本地凭证返回登录页 */
  const handleLogout = useCallback(async () => {
    try {
      await api.identity.logout()
    } catch (logoutError) {
      console.warn('auth_logout_failed', {
        operation: 'required_password_change_logout',
        error: errorDiagnostics(logoutError),
      })
    } finally {
      clearLoginTokens()
      navigate(AUTH_PATHS.schoolLogin, { replace: true })
    }
  }, [navigate])

  return (
    <>
      <AuthFormBrand />
      <form ref={validationRef} className="w-full max-w-sm" onSubmit={handleSubmit} noValidate>
        <AuthHeading
          title="先把初始密码改掉"
          description="初始密码由学校或平台下发,别人可能知道。改成只有你知道的密码后即可进入平台。"
        />

        <AuthTextField
          label="当前密码"
          id={`${fieldId}-old`}
          type="password"
          autoComplete="current-password"
          value={oldPassword}
          error={errors.old}
          onValueChange={setOldPassword}
          onBlur={() => validate(['old'])}
        />

        <AuthTextField
          label="新密码"
          id={`${fieldId}-new`}
          type="password"
          autoComplete="new-password"
          value={newPassword}
          error={errors.new}
          onValueChange={setNewPassword}
          onBlur={() => validate(['new'])}
        />
        <PasswordRuleChecklist value={newPassword} />

        <AuthTextField
          label="确认新密码"
          id={`${fieldId}-confirm`}
          type="password"
          autoComplete="new-password"
          value={confirmPassword}
          error={errors.confirm}
          onValueChange={setConfirmPassword}
          onBlur={() => validate(['confirm'])}
        />

        <AuthFormError message={formError} />

        <AuthSubmit loading={submitting}>保存并进入平台</AuthSubmit>

        <AuthQuietAction onClick={handleLogout}>退出登录</AuthQuietAction>
      </form>
    </>
  )
}
