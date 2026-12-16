import { useRef, useState } from "react";
import { Search, X } from "lucide-react";
import { cn } from "../../lib/cn";
import { IconButton } from "../IconButton";
import { Input } from "../Input";

interface SearchBoxProps {
  value: string;
  onSearch: (value: string) => void;
  placeholder: string;
  label: string;
  className?: string;
}

export function SearchBox({ value, onSearch, placeholder, label, className }: SearchBoxProps) {
  const input = useRef<HTMLInputElement>(null);
  const [applied, setApplied] = useState(value);
  const [draft, setDraft] = useState(value);

  // 地址回退和外部清除条件时恢复草稿，同时保留输入焦点。
  if (applied !== value) {
    setApplied(value);
    setDraft(value);
  }

  return (
    <form
      role="search"
      aria-label={label}
      onSubmit={(event) => {
        event.preventDefault();
        const keyword = draft.trim();
        setDraft(keyword);
        onSearch(keyword);
      }}
      className={cn("relative w-full sm:w-72", className)}
    >
      <Input
        ref={input}
        aria-label={label}
        value={draft}
        onChange={(event) => setDraft(event.target.value)}
        placeholder={placeholder}
        enterKeyHint="search"
        className={cn("pl-10 pointer-coarse:pl-12", draft && "pr-10 pointer-coarse:pr-12")}
      />
      <IconButton
        type="submit"
        icon={Search}
        size="sm"
        aria-label="搜索"
        className="absolute left-1 top-1/2 -translate-y-1/2 pointer-coarse:left-0"
      />
      {draft ? (
        <IconButton
          icon={X}
          size="sm"
          aria-label="清空搜索"
          className="absolute right-1 top-1/2 -translate-y-1/2 pointer-coarse:right-0"
          onClick={() => {
            setDraft("");
            input.current?.focus();
            onSearch("");
          }}
        />
      ) : null}
    </form>
  );
}
