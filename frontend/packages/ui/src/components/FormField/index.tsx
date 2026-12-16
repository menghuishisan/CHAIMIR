// 统一字段标签、帮助和错误，并关联单个控件的 ID 与 ARIA 属性。
import { cloneElement, useId } from "react";
import type { AriaAttributes, ReactElement, ReactNode } from "react";
import { cn } from "../../lib/cn";

interface FieldPresentation {
  label: string;
  required?: boolean;
  helper?: string;
  /** 有错误时替换帮助文案；null 表示校验通过。 */
  error?: string | null;
  className?: string;
  /** 深色面板中的标签、说明和错误使用对应语义令牌。 */
  onDark?: boolean;
}

type FieldControlProps = Pick<AriaAttributes, "aria-describedby" | "aria-invalid"> & { id?: string };

export type FormFieldProps = FieldPresentation & (
  | { group: true; children: ReactNode; htmlFor?: never; action?: never }
  | { group?: false; children: ReactElement<FieldControlProps>; htmlFor?: string; action?: ReactNode }
);

/** 单字段关联实际控件；多个控件用原生 fieldset 关联组级说明。 */
export function FormField(props: FormFieldProps) {
  const {
    label,
    required = false,
    helper,
    error,
    className,
    onDark = false,
  } = props;
  const generatedId = useId();
  const errorId = `${generatedId}-error`;
  const helperId = `${generatedId}-helper`;
  const messageId = error ? errorId : helper ? helperId : undefined;
  const name = (
    <>
      {label}
      {required && (
        <>
          <span aria-hidden="true" className={onDark ? "text-on-dark-danger" : "text-danger"}> *</span>
          <span className="sr-only">必填</span>
        </>
      )}
    </>
  );
  const nameClass = cn("text-sm font-medium", onDark ? "text-on-dark" : "text-ink");
  const message = error ? (
    <p id={errorId} role="alert" className={cn("text-xs", onDark ? "text-on-dark-danger" : "text-danger")}>
      {error}
    </p>
  ) : helper ? (
    <p id={helperId} className={cn("text-xs", onDark ? "text-on-dark-sub" : "text-ink-sub")}>
      {helper}
    </p>
  ) : null;

  if (props.group) {
    return (
      <fieldset className={cn("min-w-0", className)} aria-describedby={messageId} aria-invalid={error ? true : undefined}>
        <legend className={cn("mb-1.5", nameClass)}>{name}</legend>
        <div className="flex flex-col gap-1.5">
          {props.children}
          {message}
        </div>
      </fieldset>
    );
  }

  const { children, action, htmlFor } = props;
  const fieldId = htmlFor ?? children.props.id ?? generatedId;
  const describedBy = [children.props["aria-describedby"], messageId].filter(Boolean).join(" ") || undefined;
  const content = cloneElement(children, {
    id: fieldId,
    "aria-describedby": describedBy,
    "aria-invalid": error ? true : children.props["aria-invalid"],
  });

  return (
    <div className={cn("flex flex-col gap-1.5", className)}>
      <label htmlFor={fieldId} className={nameClass}>{name}</label>
      {action ? (
        <div className="flex items-stretch gap-3">
          <div className="min-w-0 flex-1">{content}</div>
          {action}
        </div>
      ) : content}
      {message}
    </div>
  );
}
