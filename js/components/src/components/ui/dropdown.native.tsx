import BottomSheet, { BottomSheetScrollView } from "@gorhom/bottom-sheet";
import * as DropdownMenuPrimitive from "@rn-primitives/dropdown-menu";
import {
  Check,
  CheckCircle,
  ChevronLeft,
  ChevronRight,
  Circle,
} from "lucide-react-native";
import React, {
  createContext,
  forwardRef,
  ReactNode,
  startTransition,
  useContext,
  useRef,
  useState,
} from "react";
import {
  Keyboard,
  Pressable,
  StyleSheet,
  useWindowDimensions,
  View,
  type ScrollViewProps,
} from "react-native";
import Animated, {
  runOnJS,
  useAnimatedStyle,
  useSharedValue,
  withTiming,
} from "react-native-reanimated";
import { useSafeAreaInsets } from "react-native-safe-area-context";
import {
  a,
  fontSize,
  gap,
  layout,
  ml,
  p,
  pb,
  pl,
  pr,
  pt,
  px,
  py,
  right,
} from "../../lib/theme/atoms";
import { spacing, touchTargets } from "../../lib/theme/tokens";
import { useTheme } from "../../ui";
import { DropdownContent } from "./dropdown-content";
import { MenuGroup } from "./menu";
import { ButtonPrimitive } from "./primitives/button";
import {
  objectFromObjects,
  TextContext as TextClassContext,
} from "./primitives/text";
import { Text } from "./text";

// Navigation stack context for bottom sheet menus
interface NavigationStackItem {
  key: string;
  title?: string;
  content: ReactNode | ((state: { pressed: boolean }) => ReactNode);
}

interface NavigationStackContextValue {
  stack: NavigationStackItem[];
  push: (item: NavigationStackItem) => void;
  pop: () => void;
  isNested: boolean;
}

const NavigationStackContext =
  createContext<NavigationStackContextValue | null>(null);

const useNavigationStack = () => {
  const context = useContext(NavigationStackContext);
  return context;
};

// Context to capture submenu content for mobile navigation
interface SubMenuContextValue {
  title?: string;
  renderContent: () => ReactNode;
  setRenderContent: (renderer: () => ReactNode) => void;
  setTitle: (title: string) => void;
  trigger: () => void;
  key: string | null;
}

const SubMenuContext = createContext<SubMenuContextValue | null>(null);

// Context for RadioGroup on native
interface RadioGroupContextValue {
  value?: string;
  onValueChange?: (value: string) => void;
}

const RadioGroupContext = createContext<RadioGroupContextValue | null>(null);

const menuRowStyle = [
  a.radius.all.sm,
  { minHeight: touchTargets.minimum, justifyContent: "flex-start" as const },
];

export const DropdownMenu = DropdownMenuPrimitive.Root;
export const DropdownMenuTrigger = DropdownMenuPrimitive.Trigger;
export const DropdownMenuPortal = DropdownMenuPrimitive.Portal;

export const DropdownMenuRadioGroup = forwardRef<
  React.ElementRef<typeof DropdownMenuPrimitive.RadioGroup>,
  React.ComponentPropsWithoutRef<typeof DropdownMenuPrimitive.RadioGroup>
>(({ children, value, onValueChange, ...props }, ref) => {
  return (
    <RadioGroupContext.Provider value={{ value, onValueChange }}>
      {children}
    </RadioGroupContext.Provider>
  );
});

export const DropdownMenuSub = forwardRef<any, any>(
  ({ children, ...props }, ref) => {
    const navStack = useNavigationStack();
    const [subMenuTitle, setSubMenuTitle] = useState<string | undefined>();
    const renderContentRef = useRef<(() => ReactNode) | null>(null);
    const [subMenuKey, setSubMenuKey] = useState<string | null>(null);

    const trigger = () => {
      if (renderContentRef.current && navStack) {
        const key = `submenu-${Date.now()}`;
        setSubMenuKey(key);
        navStack.push({
          key,
          title: subMenuTitle,
          content: (props: any) => {
            const renderFn = renderContentRef.current;
            return renderFn ? renderFn() : null;
          },
        });
      }
    };

    const setRenderContent = (renderer: () => ReactNode) => {
      renderContentRef.current = renderer;
    };

    const contextValue = React.useMemo(
      () => ({
        renderContent: () => renderContentRef.current?.(),
        setRenderContent,
        title: subMenuTitle,
        setTitle: setSubMenuTitle,
        trigger,
        key: subMenuKey,
      }),
      [subMenuTitle, subMenuKey, navStack],
    );

    return (
      <SubMenuContext.Provider value={contextValue}>
        {children}
      </SubMenuContext.Provider>
    );
  },
);

export const DropdownMenuBottomSheet = forwardRef<
  any,
  DropdownMenuPrimitive.ContentProps & {
    overlayStyle?: any;
    portalHost?: string;
    onContentScroll?: ScrollViewProps["onScroll"];
  }
>(function DropdownMenuBottomSheet(
  { overlayStyle, portalHost, onContentScroll, children, ...rest },
  _ref,
) {
  const { open, onOpenChange } = DropdownMenuPrimitive.useRootContext();
  const { zero: zt, theme } = useTheme();
  const sheetRef = useRef<BottomSheet>(null);
  const { width } = useWindowDimensions();
  const isWide = width >= 450;
  const sheetWidth = isWide ? 450 : width;
  const horizontalMargin = isWide ? (width - sheetWidth) / 2 : 0;

  const insets = useSafeAreaInsets();

  React.useEffect(() => {
    if (open) Keyboard.dismiss();
  }, [open]);

  const [stack, setStack] = useState<NavigationStackItem[]>([
    { key: "root", content: children },
  ]);

  React.useEffect(() => {
    setStack((prev) => {
      if (!Array.isArray(prev) || prev.length === 0) {
        return [{ key: "root", content: children }];
      }
      const newStack = [...prev];
      newStack[0] = { ...newStack[0], content: children };
      return newStack;
    });
  }, [children]);

  const slideAnim = useSharedValue(0);
  const fadeAnim = useSharedValue(1);

  const push = (item: NavigationStackItem) => {
    setStack((prev) => {
      if (!Array.isArray(prev))
        return [{ key: "root", content: children }, item];
      return [...prev, item];
    });

    slideAnim.value = 40;
    fadeAnim.value = 0;
    slideAnim.value = withTiming(0, { duration: 350 });
    fadeAnim.value = withTiming(1, { duration: 350 });
  };

  const popStack = () => {
    startTransition(() => {
      setStack((prev) => {
        if (!Array.isArray(prev) || prev.length <= 1) {
          return [{ key: "root", content: children }];
        }
        return prev.slice(0, -1);
      });
    });
  };

  const resetAnimationValues = () => {
    setTimeout(() => {
      slideAnim.value = 0;
      fadeAnim.value = 1;
    }, 5);
  };

  const pop = () => {
    if (stack.length <= 1) return;

    slideAnim.value = withTiming(40, { duration: 150 });
    fadeAnim.value = withTiming(0, { duration: 150 }, (finished) => {
      if (finished) {
        runOnJS(popStack)();
        runOnJS(resetAnimationValues)();
      }
    });
  };

  const animatedStyle = useAnimatedStyle(() => ({
    transform: [{ translateX: slideAnim.value }],
    opacity: fadeAnim.value,
  }));

  const headerAnimatedStyle = useAnimatedStyle(() => ({
    opacity: fadeAnim.value,
  }));

  const currentLevel = stack[stack.length - 1];
  const isNested = stack.length > 1;

  const onBackgroundTap = () => {
    if (sheetRef.current) sheetRef.current?.close();

    setTimeout(() => {
      onOpenChange?.(false);
    }, 300);
  };

  if (!currentLevel) {
    return null;
  }

  return (
    <DropdownMenuPrimitive.Portal hostName={portalHost}>
      <NavigationStackContext.Provider value={{ stack, push, pop, isNested }}>
        <BottomSheet
          ref={sheetRef}
          accessible={false}
          enablePanDownToClose
          enableDynamicSizing
          detached={isWide}
          bottomInset={isWide ? 0 : 0}
          backdropComponent={({ style }) => (
            <Pressable
              testID="menu-backdrop"
              style={[style, StyleSheet.absoluteFill]}
              onPress={() => onBackgroundTap()}
            />
          )}
          onClose={() => onOpenChange?.(false)}
          style={[
            overlayStyle,
            StyleSheet.flatten(rest.style),
            isWide && { marginHorizontal: horizontalMargin },
          ]}
          backgroundStyle={[zt.bg.popover, a.radius.all.md, a.shadows.md, p[1]]}
          handleIndicatorStyle={[
            a.sizes.width[12],
            a.sizes.height[1],
            zt.bg.mutedForeground,
          ]}
        >
          {isNested && (
            <Animated.View
              style={[
                headerAnimatedStyle,
                a.layout.flex.row,
                a.layout.flex.alignCenter,
                px[4],
                pb[2],
                {
                  borderBottomWidth: 1,
                  borderBottomColor: theme.colors.border,
                },
              ]}
            >
              <Pressable
                onPress={pop}
                style={[
                  a.layout.flex.row,
                  a.layout.flex.alignCenter,
                  gap.all[2],
                ]}
                hitSlop={80}
              >
                <ChevronLeft size={20} color={theme.colors.foreground} />
                {currentLevel?.title ? (
                  <Text size="lg">{currentLevel.title}</Text>
                ) : null}
              </Pressable>
            </Animated.View>
          )}
          <Animated.View style={animatedStyle}>
            <BottomSheetScrollView
              style={[px[4]]}
              onScroll={onContentScroll}
              contentContainerStyle={{
                paddingBottom: insets.bottom + 50,
                overflow: "hidden",
              }}
            >
              {/* Native portals leave the trigger's error boundaries behind.
                  Catch content failures here without unmounting the sheet. */}
              <DropdownContent
                stack={stack}
                onDismiss={() => onOpenChange?.(false)}
              />
            </BottomSheetScrollView>
          </Animated.View>
        </BottomSheet>
      </NavigationStackContext.Provider>
    </DropdownMenuPrimitive.Portal>
  );
});

export const DropdownMenuSubTrigger = forwardRef<
  any,
  DropdownMenuPrimitive.SubTriggerProps & {
    inset?: boolean;
    subMenuTitle?: string;
  } & {
    ref?: React.RefObject<DropdownMenuPrimitive.SubTriggerRef>;
    className?: string;
    inset?: boolean;
    children?: React.ReactNode;
  }
>(({ inset, children, subMenuTitle, onPress, style, ...props }, ref) => {
  const subMenuContext = useContext(SubMenuContext);
  const { icons, theme } = useTheme();

  React.useEffect(() => {
    if (
      subMenuContext &&
      subMenuTitle &&
      subMenuContext.title !== subMenuTitle
    ) {
      subMenuContext.setTitle(subMenuTitle);
    }
  }, [subMenuContext, subMenuTitle]);

  return (
    <ButtonPrimitive.Root
      {...props}
      ref={ref}
      disabled={props.disabled ?? false}
      style={(state) => [
        menuRowStyle,
        typeof style === "function" ? style(state) : style,
      ]}
      hoverStyle={{ backgroundColor: theme.colors.surfaceHover }}
      pressedStyle={{ backgroundColor: theme.colors.surface3 }}
      onPress={(event) => {
        subMenuContext?.trigger();
        onPress?.(event);
      }}
    >
      {({ pressed }) => (
        <View
          style={[
            inset && gap[2],
            layout.flex.row,
            layout.flex.alignCenter,
            { flex: 1 },
            a.radius.all.sm,
            py[1],
            pl[2],
            pr[8],
          ]}
        >
          {typeof children === "function" ? (
            children({ pressed })
          ) : typeof children === "string" ? (
            <Text>{children}</Text>
          ) : (
            children
          )}
          <View style={[a.layout.position.absolute, right[2]]}>
            <ChevronRight size={spacing[4]} color={icons.color.muted} />
          </View>
        </View>
      )}
    </ButtonPrimitive.Root>
  );
});

export const DropdownMenuSubContent = forwardRef<
  any,
  DropdownMenuPrimitive.SubContentProps & { children?: ReactNode }
>(({ children, ...props }, ref) => {
  const subMenuContext = useContext(SubMenuContext);
  const navStack = useNavigationStack();
  const prevChildrenRef = useRef<ReactNode>(null);

  React.useEffect(() => {
    if (subMenuContext && navStack) {
      if (prevChildrenRef.current === children) {
        return;
      }

      prevChildrenRef.current = children;
      subMenuContext.setRenderContent(() => children);
    }
  }, [children, subMenuContext, navStack]);

  return null;
});

export const DropdownMenuContent = forwardRef<
  any,
  DropdownMenuPrimitive.ContentProps & {
    overlayStyle?: any;
    portalHost?: string;
  }
>(({ overlayStyle, portalHost, style, children, ...props }, ref) => {
  return (
    <DropdownMenuBottomSheet {...props}>{children}</DropdownMenuBottomSheet>
  );
});

export const DropdownMenuContentWithoutPortal = forwardRef<
  any,
  DropdownMenuPrimitive.ContentProps & {
    overlayStyle?: any;
    maxHeightPercentage?: number;
  }
>(
  (
    { overlayStyle, maxHeightPercentage = 0.8, children, style, ...props },
    ref,
  ) => {
    return (
      <DropdownMenuBottomSheet {...props}>{children}</DropdownMenuBottomSheet>
    );
  },
);

export const ResponsiveDropdownMenuContent = forwardRef<
  any,
  any & { onModeChange?: (isSheet: boolean) => void }
>(({ children, onModeChange, ...props }, ref) => {
  React.useEffect(() => {
    onModeChange?.(true);
  }, [onModeChange]);

  return (
    <DropdownMenuBottomSheet ref={ref} {...props}>
      {children}
    </DropdownMenuBottomSheet>
  );
});

export const DropdownMenuItem = forwardRef<
  any,
  DropdownMenuPrimitive.ItemProps & { inset?: boolean; disabled?: boolean }
>(
  (
    { inset, disabled, style, children, closeOnPress, onPress, ...props },
    ref,
  ) => {
    const { theme } = useTheme();
    const { onOpenChange } = DropdownMenuPrimitive.useRootContext();
    return (
      <ButtonPrimitive.Root
        {...props}
        ref={ref}
        disabled={disabled}
        onPress={(event) => {
          if (closeOnPress) onOpenChange?.(false);
          onPress?.(event);
        }}
        style={(state) => [
          menuRowStyle,
          typeof style === "function" ? style(state) : style,
        ]}
        hoverStyle={{ backgroundColor: theme.colors.surfaceHover }}
        pressedStyle={{ backgroundColor: theme.colors.surface3 }}
      >
        {({ pressed }) => (
          <TextClassContext.Provider
            value={objectFromObjects([
              { color: theme.colors.popoverForeground },
              a.fontSize.base,
            ])}
          >
            <View
              style={[
                a.layout.flex.row,
                a.layout.flex.alignCenter,
                { flex: 1 },
                a.radius.all.sm,
                py[1],
                pl[2],
                pr[2],
              ]}
            >
              {typeof children === "function" ? (
                children({ pressed })
              ) : typeof children === "string" ? (
                <Text style={[inset && gap[2]]}>{children}</Text>
              ) : (
                children
              )}
            </View>
          </TextClassContext.Provider>
        )}
      </ButtonPrimitive.Root>
    );
  },
);

export const DropdownMenuCheckboxItem = forwardRef<
  any,
  DropdownMenuPrimitive.CheckboxItemProps & {
    ref?: React.RefObject<DropdownMenuPrimitive.CheckboxItemRef>;
    children?: React.ReactNode;
  }
>(({ children, checked, onCheckedChange, onPress, style, ...props }, ref) => {
  const { theme } = useTheme();

  return (
    <ButtonPrimitive.Root
      {...props}
      ref={ref}
      accessibilityRole="checkbox"
      disabled={props.disabled ?? false}
      accessibilityState={{ ...props.accessibilityState, checked }}
      style={(state) => [
        menuRowStyle,
        typeof style === "function" ? style(state) : style,
      ]}
      hoverStyle={{ backgroundColor: theme.colors.surfaceHover }}
      pressedStyle={{ backgroundColor: theme.colors.surface3 }}
      onPress={(e) => {
        onCheckedChange?.(!checked);
        onPress?.(e);
      }}
    >
      <View
        style={[
          a.layout.flex.row,
          a.layout.flex.alignCenter,
          { flex: 1 },
          a.radius.all.sm,
          py[1],
          pl[2],
          pr[2],
          pr[8],
        ]}
      >
        {children}
        <View style={[layout.position.absolute, right[2]]}>
          {checked ? (
            <CheckCircle
              size={spacing[4]}
              strokeWidth={3}
              color={theme.colors.foreground}
            />
          ) : (
            <Circle
              size={spacing[4]}
              strokeWidth={3}
              color={theme.colors.mutedForeground}
            />
          )}
        </View>
      </View>
    </ButtonPrimitive.Root>
  );
});

export const DropdownMenuRadioItem = forwardRef<
  any,
  DropdownMenuPrimitive.RadioItemProps & {
    ref?: React.RefObject<DropdownMenuPrimitive.RadioItemRef>;
    children?: React.ReactNode;
    value?: string;
  }
>(({ children, value, closeOnPress, onPress, style, ...props }, ref) => {
  const { theme } = useTheme();
  const radioGroupContext = useContext(RadioGroupContext);
  const { onOpenChange } = DropdownMenuPrimitive.useRootContext();
  const isSelected = radioGroupContext?.value === value;

  return (
    <ButtonPrimitive.Root
      {...props}
      ref={ref}
      accessibilityRole="radio"
      disabled={props.disabled ?? false}
      accessibilityState={{ ...props.accessibilityState, checked: isSelected }}
      style={(state) => [
        menuRowStyle,
        typeof style === "function" ? style(state) : style,
      ]}
      hoverStyle={{ backgroundColor: theme.colors.surfaceHover }}
      pressedStyle={{ backgroundColor: theme.colors.surface3 }}
      onPress={(e) => {
        if (value && radioGroupContext?.onValueChange) {
          radioGroupContext.onValueChange(value);
        }
        if (closeOnPress) onOpenChange?.(false);
        onPress?.(e);
      }}
    >
      <View
        style={[
          a.layout.flex.row,
          a.layout.flex.alignCenter,
          { flex: 1 },
          a.radius.all.sm,
          py[1],
          pl[2],
          pr[8],
        ]}
      >
        {children}
        {isSelected && (
          <View style={[layout.position.absolute, right[2]]}>
            <Check
              size={spacing[4]}
              strokeWidth={3}
              color={theme.colors.foreground}
            />
          </View>
        )}
      </View>
    </ButtonPrimitive.Root>
  );
});

export const DropdownMenuLabel = forwardRef<
  any,
  DropdownMenuPrimitive.LabelProps & { inset?: boolean }
>(({ inset, ...props }, ref) => {
  const { theme } = useTheme();
  return (
    <Text
      ref={ref}
      style={
        [
          px[2],
          py[2],
          { color: theme.colors.textMuted },
          a.fontSize.base,
          (inset && gap[2]) as any,
        ] as any
      }
      {...props}
    />
  );
});

export const DropdownMenuSeparator = forwardRef<
  any,
  DropdownMenuPrimitive.SeparatorProps
>((props, ref) => {
  const { theme } = useTheme();
  return (
    <View
      ref={ref}
      style={[
        {
          borderBottomWidth: 1,
          borderBottomColor: theme.colors.border,
          marginVertical: -0.5,
        },
      ]}
      {...props}
    />
  );
});

export function DropdownMenuShortcut(props: any) {
  const { theme } = useTheme();
  return (
    <Text
      style={[
        ml.auto,
        { color: theme.colors.textMuted },
        a.fontSize.sm,
        a.letterSpacing.widest,
      ]}
      {...props}
    />
  );
}

export const DropdownMenuGroup = forwardRef<
  any,
  { inset?: boolean; title?: string; children: ReactNode }
>((props, ref) => {
  const { theme } = useTheme();
  const { inset, title, children, ...rest } = props;
  return (
    <View style={[pt[2], inset && gap[2]]} ref={ref} {...rest}>
      {title && (
        <Text style={[{ color: theme.colors.textMuted }, pb[1], pl[2]]}>
          {title}
        </Text>
      )}
      <MenuGroup>{children}</MenuGroup>
    </View>
  );
});

export const DropdownMenuInfo = forwardRef<any, any>(
  ({ description, ...props }, ref) => {
    const { theme } = useTheme();
    return (
      <Text
        style={[
          { color: theme.colors.textMuted },
          pt[1],
          pl[2],
          pb[2],
          fontSize.sm,
        ]}
      >
        {description}
      </Text>
    );
  },
);
