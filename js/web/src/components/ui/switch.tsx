import { cn } from "@/lib/utils";

interface SwitchProps extends Omit<
  React.ComponentProps<"button">,
  "onClick" | "role" | "type" | "children"
> {
  checked: boolean;
  onCheckedChange: (checked: boolean) => void;
  disabled?: boolean;
  className?: string;
  size?: "sm" | "default";
  "aria-label"?: string;
}

function Switch({
  checked,
  onCheckedChange,
  disabled,
  className,
  size = "default",
  "aria-label": ariaLabel,
  ...props
}: SwitchProps) {
  const isSmall = size === "sm";
  return (
    <button
      {...props}
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={ariaLabel}
      disabled={disabled}
      onClick={() => onCheckedChange(!checked)}
      className={cn(
        "relative inline-flex shrink-0 cursor-pointer rounded-full border-2 border-transparent transition-colors disabled:cursor-not-allowed disabled:opacity-50",
        checked ? "bg-info" : "bg-danger",
        isSmall ? "h-4 w-7" : "h-5 w-9",
        className,
      )}
    >
      <span
        className={cn(
          "pointer-events-none inline-block rounded-full bg-white shadow-sm transition-transform",
          isSmall ? "size-3" : "size-4",
          checked
            ? isSmall
              ? "translate-x-3"
              : "translate-x-4"
            : "translate-x-0",
        )}
      />
    </button>
  );
}

export { Switch };
