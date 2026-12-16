// login-state 是登录页的状态机:三种登录方式共用的输入、就近错误、提交与落点判定。
// 与呈现分开的理由是这些规则跨视图共享 —— 密码在手机号与校内账号两种方式间沿用,
// 学校代号在校内账号与统一认证间沿用,切换方式只清错误不清输入,
// 这些行为写在表单组件里就会随视图各长一套。表单长什么样见 login.tsx。
// 当前登录方式与凭据类型写进地址(?view=account / ?method=sms),刷新不回到默认(设计 §7.1);
// 密码与验证码只在内存里,不进地址和本地存储(CLAUDE.md §9)。

import { useCallback, useEffect, useState } from 'react'
import type { FormEvent } from 'react'
import { useNavigate } from 'react-router'
import type { LoginResponse, TenantOption } from '@chaimir/api-client'
import { SmsScene } from '@chaimir/api-client'
import { api } from '../../../../app/api'
import { completeLogin } from '../../../../utils/authSession'
import { userFacingErrorMessage } from '../../../../utils/userFacingError'
import {
  passwordRequiredError,
  phoneError,
  requiredError,
  useSmsCooldown,
} from '../../authForm'
import { useUrlState } from '../../../../hooks'
import { useFormValidation } from '../../../../hooks/useFormValidation'
import { clearPendingTenantLogin, setPendingTenantLogin } from './pendingLogin'

/** LoginView 登录方式:手机号、校内账号、学校统一认证 */
type LoginView = 'phone' | 'account' | 'sso'

/** PhoneLoginMethod 手机号登录的凭据类型 */
export type PhoneLoginMethod = 'password' | 'sms'

/** 登录页地址参数:只有「用哪种方式」,不含任何输入内容 */
const LOGIN_QUERY = {
  view: { defaultValue: 'phone', allowed: ['phone', 'account', 'sso'] },
  method: { defaultValue: 'password', allowed: ['password', 'sms'] },
} as const

export interface LoginController {
  validationRef: (element: HTMLElement | null) => void
  view: LoginView
  /** switchView 换登录方式:清空错误但保留已填内容 */
  switchView: (next: LoginView) => void
  phoneMethod: PhoneLoginMethod
  setPhoneMethod: (method: PhoneLoginMethod) => void

  phone: string
  setPhone: (value: string) => void
  password: string
  setPassword: (value: string) => void
  smsCode: string
  setSmsCode: (value: string) => void
  tenantCode: string
  setTenantCode: (value: string) => void
  accountNo: string
  setAccountNo: (value: string) => void
  remember: boolean
  setRemember: (value: boolean) => void

  /** errors 就近字段错误;blurXxx 在离开字段时写入 */
  errors: Record<string, string | null>
  blurPhone: () => void
  blurPassword: () => void
  blurSmsCode: () => void
  blurTenantCode: () => void
  blurAccountNo: () => void

  /** formError 提交/发送失败的用户向说明(后端裁决结果) */
  formError: string | null
  submitting: boolean
  sendingSms: boolean
  /** smsCooldown 距离可重发验证码的剩余秒数 */
  smsCooldown: number
  sendSms: () => void

  submitPhone: (event: FormEvent<HTMLFormElement>) => void
  submitAccount: (event: FormEvent<HTMLFormElement>) => void
  submitSso: (event: FormEvent<HTMLFormElement>) => void
}

/**
 * useLoginController 持有登录页全部输入与提交流程。
 * 登录落点统一由会话能力按服务端角色、改密要求及待恢复地址决定。
 */
export function useLoginController(): LoginController {
  const navigate = useNavigate()

  const [query, setQuery] = useUrlState(LOGIN_QUERY)
  const view = query.view as LoginView
  const phoneMethod = query.method as PhoneLoginMethod
  const setPhoneMethod = useCallback((method: PhoneLoginMethod) => setQuery({ method }), [setQuery])
  const [phone, setPhone] = useState('')
  const [password, setPassword] = useState('')
  const [smsCode, setSmsCode] = useState('')
  const [tenantCode, setTenantCode] = useState('')
  const [accountNo, setAccountNo] = useState('')
  const [remember, setRemember] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [sendingSms, setSendingSms] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const { errors, validate, validateSubmit, validationRef, reset: resetValidation } = useFormValidation(() => ({
    phone: phoneError(phone, '手机号'),
    password: passwordRequiredError(password, '请输入密码'),
    smsCode: requiredError(smsCode, '请输入验证码'),
    tenantCode: requiredError(tenantCode, '请输入学校代号'),
    accountNo: requiredError(accountNo, '请输入学号或工号'),
  }), `${view}:${phoneMethod}`)
  const { seconds: smsCooldown, start: startSmsCooldown } = useSmsCooldown()

  // 进入登录页即清除上一轮多校选择暂存的凭证
  useEffect(() => {
    clearPendingTenantLogin()
  }, [])

  const blurPhone = useCallback(() => {
    validate(['phone'])
  }, [validate])

  const blurPassword = useCallback(() => {
    validate(['password'])
  }, [validate])

  const blurSmsCode = useCallback(() => {
    validate(['smsCode'])
  }, [validate])

  const blurTenantCode = useCallback(() => {
    validate(['tenantCode'])
  }, [validate])

  const blurAccountNo = useCallback(() => {
    validate(['accountNo'])
  }, [validate])

  /** finishLogin 清除选校凭据并由会话能力决定登录落点。 */
  const finishLogin = useCallback(
    (response: LoginResponse) => {
      clearPendingTenantLogin()
      navigate(completeLogin(response), { replace: true })
    },
    [navigate],
  )

  /** enterTenantSelect 暂存凭证进入多学校选择(凭证仅存内存) */
  const enterTenantSelect = useCallback(
    (tenants: TenantOption[], method: Parameters<typeof setPendingTenantLogin>[0]['method']) => {
      setPendingTenantLogin({ tenants, remember, method })
      navigate('/auth/tenant-select')
    },
    [navigate, remember],
  )

  /** sendSms 发送登录验证码并启动重发倒计时 */
  const sendSms = useCallback(async () => {
    if (!validateSubmit(['phone'])) return
    setSendingSms(true)
    setFormError(null)
    try {
      await api.identity.sendSMS({ phone: phone.trim(), scene: SmsScene.LOGIN })
      startSmsCooldown()
    } catch (sendError) {
      setFormError(userFacingErrorMessage(sendError, '验证码发送失败,请稍后重试。'))
    } finally {
      setSendingSms(false)
    }
  }, [phone, startSmsCooldown, validateSubmit])

  /** submitPhone 手机号登录(密码或验证码两种凭据);一号多校时转入选校页 */
  const submitPhone = useCallback(
    async (event: FormEvent<HTMLFormElement>) => {
      event.preventDefault()
      if (!validateSubmit(['phone', phoneMethod === 'password' ? 'password' : 'smsCode'])) return

      setSubmitting(true)
      setFormError(null)
      try {
        if (phoneMethod === 'password') {
          const response = await api.identity.loginPhone({ phone: phone.trim(), password, remember })
          if (response.need_select_tenant && response.tenants && response.tenants.length > 0) {
            enterTenantSelect(response.tenants, { type: 'phone', phone: phone.trim(), password })
            return
          }
          finishLogin(response)
        } else {
          const response = await api.identity.loginSMS({ phone: phone.trim(), code: smsCode.trim(), remember })
          if (response.need_select_tenant && response.tenants && response.tenants.length > 0) {
            enterTenantSelect(response.tenants, { type: 'sms', phone: phone.trim(), code: smsCode.trim() })
            return
          }
          finishLogin(response)
        }
      } catch (loginError) {
        setFormError(
          userFacingErrorMessage(
            loginError,
            phoneMethod === 'password' ? '登录失败,请检查手机号和密码后重试。' : '登录失败,请检查验证码后重试。',
          ),
        )
      } finally {
        setSubmitting(false)
      }
    },
    [finishLogin, enterTenantSelect, password, phone, phoneMethod, remember, smsCode, validateSubmit],
  )

  /** submitAccount 学校代号 + 学号/工号登录(学校已定,不存在选校分支) */
  const submitAccount = useCallback(
    async (event: FormEvent<HTMLFormElement>) => {
      event.preventDefault()
      if (!validateSubmit(['tenantCode', 'accountNo', 'password'])) return

      setSubmitting(true)
      setFormError(null)
      try {
        const response = await api.identity.loginNo({
          tenant_code: tenantCode.trim(),
          no: accountNo.trim(),
          password,
          remember,
        })
        finishLogin(response)
      } catch (loginError) {
        setFormError(userFacingErrorMessage(loginError, '登录失败,请检查学校代号、账号和密码后重试。'))
      } finally {
        setSubmitting(false)
      }
    },
    [accountNo, finishLogin, password, remember, tenantCode, validateSubmit],
  )

  /** submitSso 进入该学校的统一认证中转页(认证由学校侧完成) */
  const submitSso = useCallback(
    (event: FormEvent<HTMLFormElement>) => {
      event.preventDefault()
      if (!validateSubmit(['tenantCode'])) return
      navigate(`/auth/sso/${encodeURIComponent(tenantCode.trim())}`)
    },
    [navigate, tenantCode, validateSubmit],
  )

  /** switchView 切换登录方式表单,清空上一种方式留下的错误 */
  const switchView = useCallback(
    (next: LoginView) => {
      setQuery({ view: next })
      setFormError(null)
      resetValidation()
    },
    [resetValidation, setQuery],
  )

  return {
    validationRef,
    view,
    switchView,
    phoneMethod,
    setPhoneMethod,
    phone,
    setPhone,
    password,
    setPassword,
    smsCode,
    setSmsCode,
    tenantCode,
    setTenantCode,
    accountNo,
    setAccountNo,
    remember,
    setRemember,
    errors,
    blurPhone,
    blurPassword,
    blurSmsCode,
    blurTenantCode,
    blurAccountNo,
    formError,
    submitting,
    sendingSms,
    smsCooldown,
    sendSms,
    submitPhone,
    submitAccount,
    submitSso,
  }
}
