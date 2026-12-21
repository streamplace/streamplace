import { Portal } from "@rn-primitives/portal";
import { CheckCircle, Info, X, XCircle } from "lucide-react-native";
import { useEffect, useRef, useState } from "react";
import {
  Platform,
  Pressable,
  StyleSheet,
  useWindowDimensions,
  View,
  ViewStyle,
} from "react-native";
import {
  GestureDetector,
  useCompetingGestures,
  useHoverGesture,
  usePanGesture,
} from "react-native-gesture-handler";
import Animated, {
  cancelAnimation,
  Easing,
  ReduceMotion,
  runOnJS,
  useAnimatedProps,
  useAnimatedStyle,
  useSharedValue,
  withTiming,
} from "react-native-reanimated";
import { useSafeAreaInsets } from "react-native-safe-area-context";
import { Circle, Svg } from "react-native-svg";
import { useTheme } from "../../lib/theme/theme";
import { motion, shadows } from "../../lib/theme/tokens";
import { Button } from "./button";
import { Text } from "./text";

type Position =
  | "auto"
  | "top-left"
  | "top-center"
  | "top-right"
  | "bottom-left"
  | "bottom-center"
  | "bottom-right";

type ToastConfig = {
  title?: string;
  description?: string;
  duration?: number;
  actionLabel?: string;
  onAction?: () => void;
  onClose?: () => void;
  variant?: "default" | "success" | "error" | "info";
  render?: (props: {
    close: () => void;
    action?: () => void;
  }) => React.ReactNode;
  position?: Position;
  iconLeft?: React.ComponentType<any>;
  iconRight?: React.ComponentType<any>;
  onToastPress?: () => void;
};

type ToastState = {
  id: string;
  open: boolean;
  title?: string;
  description?: string;
  duration: number;
  actionLabel?: string;
  onAction?: () => void;
  onClose?: () => void;
  variant?: "default" | "success" | "error" | "info";
  render?: (props: {
    close: () => void;
    action?: () => void;
  }) => React.ReactNode;
  position: Position;
  iconLeft?: React.ComponentType<any>;
  iconRight?: React.ComponentType<any>;
  onToastPress?: () => void;
};

class ToastManager {
  private listeners: Set<(state: ToastState[]) => void> = new Set();
  private toasts: ToastState[] = [];
  private toastHeights: Map<string, number> = new Map();

  private hoverListeners: Set<(isHovered: boolean) => void> = new Set();
  private isHovered: boolean = false;

  show(config: ToastConfig) {
    const toast: ToastState = {
      id: Math.random().toString(36).slice(2, 12),
      open: true,
      title: config.title,
      description: config.description,
      duration: config.duration ?? 3,
      actionLabel: config.actionLabel,
      onAction: config.onAction,
      onClose: config.onClose,
      variant: config.variant ?? "default",
      render: config.render,
      position: config.position ?? "auto",
      iconLeft: config.iconLeft,
      iconRight: config.iconRight,
      onToastPress: config.onToastPress,
    };

    this.toasts = [...this.toasts, toast];
    this.notifyListeners();
    return toast.id;
  }

  getToasts() {
    return this.toasts;
  }

  hide(id: string) {
    const toast = this.toasts.find((t) => t.id === id);
    if (toast?.onClose) {
      toast.onClose();
    }
    this.toasts = this.toasts.map((toast) =>
      toast.id === id ? { ...toast, open: false } : toast,
    );
    this.notifyListeners();

    setTimeout(() => {
      this.toasts = this.toasts.filter((toast) => toast.id !== id);
      this.notifyListeners();
    }, 500);
  }

  subscribe(listener: (state: ToastState[]) => void) {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  subscribeHover(listener: (isHovered: boolean) => void) {
    this.hoverListeners.add(listener);
    return () => {
      this.hoverListeners.delete(listener);
    };
  }

  setHovered(hovered: boolean) {
    this.isHovered = hovered;
    this.notifyHoverListeners();
  }

  updateToastHeight(id: string, height: number) {
    this.toastHeights.set(id, height);
  }

  getToastHeight(id: string): number {
    return this.toastHeights.get(id) || 100; // Default fallback height
  }

  private notifyListeners() {
    this.listeners.forEach((listener) => listener(this.toasts));
  }

  private notifyHoverListeners() {
    this.hoverListeners.forEach((listener) => listener(this.isHovered));
  }
}

const toastManager = new ToastManager();

export const toast = {
  show: (
    title: string,
    description?: string,
    options?: {
      duration?: number;
      actionLabel?: string;
      onAction?: () => void;
      onClose?: () => void;
      variant?: "default" | "success" | "error" | "info";
      position?: Position;
      iconLeft?: React.ComponentType<any>;
      iconRight?: React.ComponentType<any>;
      onToastPress?: () => void;
    },
  ) => {
    return toastManager.show({
      title,
      description,
      ...options,
    });
  },
  hide: (id?: string) => {
    if (id) {
      toastManager.hide(id);
    } else {
      const toasts = toastManager.getToasts();
      if (toasts.length > 0) {
        toastManager.hide(toasts[toasts.length - 1].id);
      }
    }
  },
  showManual: (
    render: (props: {
      close: () => void;
      action?: () => void;
    }) => React.ReactNode,
    options?: {
      duration?: number;
      actionLabel?: string;
      onAction?: () => void;
      onClose?: () => void;
      variant?: "default" | "success" | "error" | "info";
      position?: Position;
      iconLeft?: React.ComponentType<any>;
      iconRight?: React.ComponentType<any>;
      onToastPress?: () => void;
    },
  ) => {
    toastManager.show({
      render,
      ...options,
    });
  },
};

export function useToast() {
  const [toasts, setToasts] = useState<ToastState[]>([]);

  useEffect(() => {
    return toastManager.subscribe(setToasts);
  }, []);

  return {
    toasts,
    ...toast,
  };
}

export function ToastProvider() {
  const [toasts, setToasts] = useState<ToastState[]>([]);

  useEffect(() => {
    return toastManager.subscribe(setToasts);
  }, []);

  const toastsByPosition = toasts.reduce(
    (acc, toast) => {
      const { position } = toast;
      if (!acc[position]) {
        acc[position] = [];
      }
      acc[position].push(toast);
      return acc;
    },
    {} as Record<Position, ToastState[]>,
  );

  return (
    <>
      {Object.entries(toastsByPosition).map(([position, toasts]) => (
        <ToastContainer
          key={position}
          position={position as Position}
          toasts={toasts}
        />
      ))}
    </>
  );
}

function ToastContainer({
  position = "auto",
  toasts,
}: {
  position?: Position;
  toasts: ToastState[];
}) {
  const insets = useSafeAreaInsets();
  const { theme } = useTheme();
  const isWeb = Platform.OS === "web";
  const { width } = useWindowDimensions();
  const isDesktop = isWeb && width >= 768;
  const isTop = position.includes("top");
  const visibleToasts = toasts.slice(-4);
  const prevToastIds = useRef<string[]>(visibleToasts.map((t) => t.id));
  const allKnownToastIds = useRef<Set<string>>(
    new Set(toasts.map((t) => t.id)),
  );
  const [isHovered, setIsHovered] = useState(false);

  useEffect(() => {
    return toastManager.subscribeHover(setIsHovered);
  }, []);

  useEffect(() => {
    const currentIds = visibleToasts.map((t) => t.id);
    const hasNewToast = currentIds.some(
      (id) => !allKnownToastIds.current.has(id),
    );

    if (hasNewToast && isHovered) {
      // Brand new toast arrived while expanded - collapse momentarily
      toastManager.setHovered(false);
      setTimeout(() => {
        toastManager.setHovered(true);
      }, 700);
    } else if (isHovered) {
      toastManager.setHovered(true);
      setTimeout(() => {
        toastManager.setHovered(true);
      }, 700);
    }

    // Update known toast IDs
    toasts.forEach((t) => allKnownToastIds.current.add(t.id));
    prevToastIds.current = currentIds;
  }, [visibleToasts, isHovered, toasts]);

  const setHovered = (value: boolean) => toastManager.setHovered(value);

  const pan = usePanGesture({
    onUpdate: (event) => {
      const velocity = isTop ? -event.velocityY : event.velocityY;
      if (velocity > 500) {
        runOnJS(setHovered)(true);
      } else if (velocity < -500) {
        runOnJS(setHovered)(false);
      }
    },
    onDeactivate: (event) => {
      const translationY = isTop ? -event.translationY : event.translationY;
      if (translationY > 50) {
        runOnJS(setHovered)(true);
      } else if (translationY < -50) {
        runOnJS(setHovered)(false);
      }
    },
  });

  const hover = useHoverGesture({
    onActivate: () => {
      runOnJS(setHovered)(true);
    },
    onDeactivate: () => {
      runOnJS(setHovered)(false);
    },
  });

  const getPositionStyle = (): ViewStyle => {
    const resolvedPosition =
      position === "auto"
        ? isDesktop
          ? "bottom-right"
          : "top-center"
        : position;

    return {
      position: "absolute",
      zIndex: 1000,
      paddingHorizontal: isDesktop ? 0 : theme.spacing[4],

      ...(resolvedPosition.includes("top") && {
        top: insets.top + theme.spacing[4],
      }),
      ...(resolvedPosition.includes("bottom") && {
        bottom: insets.bottom + theme.spacing[4],
      }),
      ...(resolvedPosition.includes("left") && {
        left: insets.left + theme.spacing[4],
        alignItems: "flex-start",
      }),
      ...(resolvedPosition.includes("right") && {
        right: insets.right + theme.spacing[4],
        alignItems: "flex-end",
      }),
      ...(resolvedPosition.includes("center")
        ? {
            left: 0,
            right: 0,
            alignItems: "center",
          }
        : isDesktop
          ? { width: 400 }
          : { width: "100%", maxWidth: 400 }),
    };
  };

  const stackStyle: ViewStyle = isDesktop
    ? { width: 400 }
    : { width: "100%", maxWidth: 400 };

  const toastItems = (
    <View style={stackStyle}>
      {visibleToasts.reverse().map((toastState, index) => (
        <Toast
          key={toastState.id}
          {...toastState}
          onOpenChange={(open) => {
            if (!open) toastManager.hide(toastState.id);
          }}
          index={index}
          isLatest={index === 0}
          position={
            position === "auto"
              ? isDesktop
                ? "bottom-right"
                : "top-center"
              : position
          }
        />
      ))}
    </View>
  );

  return (
    <Portal name="toasties">
      <View pointerEvents="box-none" style={getPositionStyle()}>
        {isWeb ? (
          <GestureDetector gesture={hover}>{toastItems}</GestureDetector>
        ) : (
          <GestureDetector gesture={pan}>{toastItems}</GestureDetector>
        )}
      </View>
    </Portal>
  );
}

export function AndMore({ more }: { more: number }) {
  const { theme } = useTheme();
  return (
    <View
      style={{
        padding: theme.spacing[2],
        paddingHorizontal: theme.spacing[4],
        backgroundColor: theme.colors.surface2,
        borderColor: theme.colors.borderStrong,
        borderWidth: 1,
        borderRadius: theme.borderRadius.full,
        marginTop: theme.spacing[2],
        alignSelf: "center",
      }}
    >
      <Text size="sm" style={{ color: theme.colors.text3 }}>
        and {more} more notification
        {more === 1 ? "" : "s"}
      </Text>
    </View>
  );
}

type PartialBy<T, K extends keyof T> = Omit<T, K> & Partial<Pick<T, K>>;

type ToastProps = PartialBy<Omit<ToastState, "id" | "open">, "position"> & {
  id?: string;
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  index?: number;
  isLatest?: boolean;
};

const AnimatedCircle = Animated.createAnimatedComponent(Circle);

function CloseButton({
  onPress,
  isLatest,
  duration,
  animatedCircleProps,
  theme,
  RADIUS,
  CIRCUMFERENCE,
}: {
  onPress: () => void;
  isLatest: boolean;
  duration: number;
  animatedCircleProps: any;
  theme: any;
  RADIUS: number;
  CIRCUMFERENCE: number;
}) {
  return (
    <Pressable
      onPress={onPress}
      style={{
        alignItems: "center",
        justifyContent: "center",
      }}
    >
      <Svg
        width={RADIUS * 2}
        height={RADIUS * 2}
        viewBox={`0 0 ${RADIUS * 2 + 2} ${RADIUS * 2 + 2}`}
      >
        <AnimatedCircle
          stroke={theme.colors.borderStrong}
          fill="transparent"
          strokeWidth="2"
          r={RADIUS}
          cx={RADIUS + 1}
          cy={RADIUS + 1}
        />
        {isLatest && duration > 0 && (
          <AnimatedCircle
            animatedProps={animatedCircleProps}
            stroke={theme.colors.primary}
            fill="transparent"
            strokeWidth="2"
            strokeDasharray={CIRCUMFERENCE}
            r={RADIUS}
            cx={RADIUS + 1}
            cy={RADIUS + 1}
            rotation="-90"
            originX={RADIUS + 1}
            originY={RADIUS + 1}
            strokeLinecap="round"
          />
        )}
      </Svg>
      <View style={{ position: "absolute" }}>
        <X color={theme.colors.text2} size={12} />
      </View>
    </Pressable>
  );
}

export function Toast({
  open = false,
  onOpenChange = () => {},
  title = "",
  description,
  actionLabel = "Action",
  onAction,
  duration = 60,
  index = 0,
  isLatest = true,
  variant = "default",
  render,
  position = "auto",
  id,
  iconLeft: IconLeft,
  iconRight: IconRight,
  onToastPress,
}: ToastProps) {
  const [isHovered, setIsHovered] = useState(false);
  const progress = useSharedValue(1);
  const remainingTime = useSharedValue(duration * 1000);
  const wasOpen = useRef(open);
  const [measuredHeight, setMeasuredHeight] = useState(100);
  const { theme } = useTheme();
  const isWeb = Platform.OS === "web";
  const { width } = useWindowDimensions();
  const isDesktop = isWeb && width >= 768;

  const { top, bottom } = useSafeAreaInsets();

  const isTop = position.includes("top");

  const RADIUS = 12;
  const CIRCUMFERENCE = 2 * Math.PI * RADIUS;

  const dismissTranslateY = useSharedValue(0);
  const dismissTranslateX = useSharedValue(0);

  // Auto-select iconLeft based on variant if not provided
  const defaultIconLeft =
    !IconLeft && !onAction
      ? variant === "success"
        ? CheckCircle
        : variant === "error"
          ? XCircle
          : variant === "info"
            ? Info
            : null
      : null;
  const FinalIconLeft = IconLeft || defaultIconLeft;
  const FinalIconRight = IconRight;

  const animatedCircleProps = useAnimatedProps(() => {
    return {
      strokeDashoffset: CIRCUMFERENCE * (1 - progress.value),
    };
  });

  const opacity = useSharedValue(0);
  const translateY = useSharedValue(isTop ? -100 : 100);
  const scale = useSharedValue(1 - index * 0.05);

  useEffect(() => {
    return toastManager.subscribeHover(setIsHovered);
  }, []);

  useEffect(() => {
    if (open && !wasOpen.current) {
      // Toast just opened
      progress.value = 1;
      remainingTime.value = duration * 1000;
    }
    wasOpen.current = open;

    if (!open) {
      // Close animation
      opacity.value = withTiming(0, { duration: motion.base });
      translateY.value = withTiming(isTop ? -100 : 100, {
        duration: motion.base,
      });
      return;
    }

    if (isHovered) {
      // Stack vertically with proper spacing when hovered
      // Calculate cumulative height of all toasts before this one
      let cumulativeHeight = 0;
      const allToasts = toastManager.getToasts().slice(-4).reverse(); // Get visible toasts in same order as rendered
      for (let i = 0; i < index; i++) {
        if (allToasts[i]) {
          cumulativeHeight += toastManager.getToastHeight(allToasts[i].id) + 8; // height + gap
        }
      }

      translateY.value = withTiming(
        isTop ? cumulativeHeight : -cumulativeHeight,
        {
          duration: motion.slow,
          easing: Easing.bezier(...motion.bezier),
        },
      );
      scale.value = withTiming(1, {
        duration: motion.slow,
        easing: Easing.bezier(...motion.bezier),
      });
      opacity.value = withTiming(1, {
        duration: motion.slow,
        easing: Easing.bezier(...motion.bezier),
      });
    } else {
      // Compact stacked view when not hovered
      translateY.value = withTiming((isTop ? index : -index) * 15, {
        duration: motion.slow,
        easing: Easing.bezier(...motion.bezier),
      });
      scale.value = withTiming(1 - index * 0.1, {
        duration: motion.slow,
        easing: Easing.bezier(...motion.bezier),
      });
      opacity.value = withTiming(isLatest ? 1 : 0.95, {
        duration: motion.slow,
        easing: Easing.bezier(...motion.bezier),
      });
    }
  }, [open, isHovered, index, isLatest, measuredHeight, duration, id]);

  useEffect(() => {
    if (open && isLatest && duration > 0) {
      if (isHovered) {
        cancelAnimation(progress);
        remainingTime.value = progress.value * duration * 1000;
      } else {
        // Keep the dismiss timer running when Reduce Motion / disabled animations is active.
        progress.value = withTiming(
          0,
          {
            duration: remainingTime.value,
            easing: Easing.linear,
            reduceMotion: ReduceMotion.Never,
          },
          (finished) => {
            if (finished) {
              runOnJS(onOpenChange)(false);
            }
          },
        );
      }
    } else {
      cancelAnimation(progress);
    }

    return () => {
      cancelAnimation(progress);
    };
  }, [open, isLatest, isHovered, duration]);

  const dismissGestureVertical = usePanGesture({
    enabled: isLatest && !isHovered,
    activeOffsetY: isTop ? [-10, 999999] : [-999999, 10],
    onUpdate: (event) => {
      const direction = isTop ? -1 : 1;
      const movement = event.translationY * direction;
      if (movement > 0) {
        dismissTranslateY.value = event.translationY;
        dismissTranslateX.value = 0;
      }
    },
    onDeactivate: (event) => {
      const direction = isTop ? -1 : 1;
      const movement = event.translationY * direction;
      const velocity = event.velocityY * direction;

      if (movement > 50 || velocity > 500) {
        // Dismiss - slide out in expansion direction
        dismissTranslateY.value = withTiming(
          isTop ? -200 : 200,
          { duration: motion.base },
          (finished) => {
            if (finished) {
              runOnJS(onOpenChange)(false);
            }
          },
        );
        opacity.value = withTiming(0, { duration: motion.base });
      } else {
        // Spring back
        dismissTranslateY.value = withTiming(0, { duration: 200 });
      }
    },
  });

  const dismissGestureHorizontal = usePanGesture({
    enabled: isLatest || isHovered,
    activeOffsetX: [-10, 10],
    onUpdate: (event) => {
      if (event.translationX < 0) {
        dismissTranslateX.value = event.translationX;
        dismissTranslateY.value = 0;
      }
    },
    onDeactivate: (event) => {
      // Check for horizontal swipe left
      if (event.translationX < -100 || event.velocityX < -500) {
        dismissTranslateX.value = withTiming(
          -400,
          { duration: motion.base },
          (finished) => {
            if (finished) {
              runOnJS(onOpenChange)(false);
            }
          },
        );
        opacity.value = withTiming(0, { duration: motion.base });
      } else {
        // Spring back
        dismissTranslateX.value = withTiming(0, { duration: 200 });
      }
    },
  });

  const dismissGesture = useCompetingGestures(
    dismissGestureVertical,
    dismissGestureHorizontal,
  );

  const animatedStyle = useAnimatedStyle(() => {
    return {
      opacity: opacity.value,
      transform: [
        // +22 is to get it just below the header
        {
          translateY:
            translateY.value +
            dismissTranslateY.value +
            (isTop ? top / 2 : -bottom),
        },
        { translateX: dismissTranslateX.value },
        { scale: scale.value },
      ],
      zIndex: 1000 - index,
    };
  });

  // One neutral elevated surface for every variant. The state reads through
  // the accent-colored left icon, not a flooded background — matches the
  // restrained, surface-based chrome used across the app.
  const toastSurface = {
    backgroundColor: theme.colors.surface2,
    borderColor: theme.colors.borderStrong,
  };
  const accentColor = {
    default: theme.colors.text3,
    success: theme.colors.success,
    error: theme.colors.destructive,
    info: theme.colors.info,
  }[variant];

  const buttonTypeMap = {
    default: "primary",
    success: "success",
    error: "primary",
    info: "secondary",
  } as const;

  return (
    <Animated.View
      onLayout={(l) => {
        const height = l.nativeEvent.layout.height;
        setMeasuredHeight(height);
        if (id) {
          toastManager.updateToastHeight(id, height);
        }
      }}
      style={[
        isLatest
          ? styles.containerLatest
          : isTop
            ? styles.containerTop
            : styles.containerBottom,
        animatedStyle,
      ]}
    >
      <GestureDetector gesture={dismissGesture}>
        <Pressable
          onPress={onToastPress}
          disabled={!onToastPress}
          style={[
            styles.toast,
            shadows.lg,
            {
              borderRadius: theme.borderRadius.lg,
              flexDirection: "column",
              justifyContent: "space-between",
              alignItems: "center",
              paddingVertical: theme.spacing[3],
              paddingHorizontal: theme.spacing[4],
              width: "100%",
            },
            toastSurface,
          ]}
        >
          {render ? (
            render({ close: () => onOpenChange(false), action: onAction })
          ) : (
            <>
              <View
                style={{
                  flexDirection: "row",
                  alignItems: "center",
                  justifyContent: "space-between",
                  width: "100%",
                  gap: theme.spacing[3],
                }}
              >
                <View
                  style={{
                    flexDirection: "row",
                    flex: 1,
                    alignItems: description ? "flex-start" : "center",
                    gap: theme.spacing[3],
                  }}
                >
                  {FinalIconLeft && (
                    <FinalIconLeft
                      color={accentColor}
                      size={18}
                      style={description ? { marginTop: 1 } : undefined}
                    />
                  )}
                  <View style={{ flex: 1, gap: 2 }}>
                    <Text size="sm" weight="medium">
                      {title}
                    </Text>
                    {description ? (
                      <Text size="sm" style={{ color: theme.colors.text3 }}>
                        {description}
                      </Text>
                    ) : null}
                  </View>
                </View>
                {FinalIconRight && !onAction ? (
                  <View
                    style={{
                      gap: theme.spacing[2],
                      height: "100%",
                      justifyContent: "space-between",
                    }}
                  >
                    <Pressable onPress={onToastPress}>
                      <FinalIconRight color={theme.colors.text2} size={18} />
                    </Pressable>
                    <CloseButton
                      onPress={() => onOpenChange(false)}
                      isLatest={isLatest}
                      duration={duration}
                      animatedCircleProps={animatedCircleProps}
                      theme={theme}
                      RADIUS={RADIUS}
                      CIRCUMFERENCE={CIRCUMFERENCE}
                    />
                  </View>
                ) : !onAction ? (
                  <CloseButton
                    onPress={() => onOpenChange(false)}
                    isLatest={isLatest}
                    duration={duration}
                    animatedCircleProps={animatedCircleProps}
                    theme={theme}
                    RADIUS={RADIUS}
                    CIRCUMFERENCE={CIRCUMFERENCE}
                  />
                ) : null}
              </View>
              {onAction && (
                <View
                  style={{
                    gap: theme.spacing[1],
                    flexDirection: "row",
                    justifyContent: "flex-end",
                    width: "100%",
                  }}
                >
                  {/* No explicit label color: Text inherits the variant's
                      foreground via ButtonTextColorContext — an override
                      painted text1 onto the Paper/Ink primary fill, making
                      the label invisible. */}
                  <Button
                    width="min"
                    variant={buttonTypeMap[variant]}
                    onPress={onAction}
                  >
                    <Text>{actionLabel}</Text>
                  </Button>
                  <Button
                    variant="secondary"
                    width="min"
                    onPress={() => onOpenChange(false)}
                  >
                    <Text>Close</Text>
                  </Button>
                </View>
              )}
            </>
          )}
        </Pressable>
      </GestureDetector>
    </Animated.View>
  );
}

const styles = StyleSheet.create({
  providerContainer: {
    position: "absolute",
    zIndex: 1000,
  },
  containerLatest: {
    width: "100%",
    alignItems: "center",
  },
  containerBottom: {
    position: "absolute",
    bottom: 0,
    left: 0,
    right: 0,
    alignItems: "center",
  },
  containerTop: {
    position: "absolute",
    top: 0,
    left: 0,
    right: 0,
    alignItems: "center",
  },
  toast: {
    opacity: 0.99,
    borderWidth: 1,
    gap: 8,
  },
  button: {
    borderWidth: 1,
    borderRadius: 8,
    alignItems: "center",
    justifyContent: "center",
    backgroundColor: "transparent",
  },
});
