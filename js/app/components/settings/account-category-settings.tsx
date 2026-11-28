import { LiquidGlassView } from "@callstack/liquid-glass";
import { useNavigation } from "@react-navigation/native";
import {
  Button,
  Icon,
  MenuContainer,
  MenuGroup,
  MenuSeparator,
  Text,
  useNetworkName,
  useTheme,
  useTranslation,
  View,
  zero,
} from "@streamplace/components";
import { formatHandle, formatHandleWithAt } from "@streamplace/core";
import { useNameColorPicker } from "components/name-color-picker/name-color-picker";
import { Image } from "expo-image";
import {
  Award,
  ChevronRight,
  Edit3,
  FileVideo,
  LogOut,
  Palette,
  X,
} from "lucide-react-native";
import { Platform, ScrollView } from "react-native";
import { useStore } from "store";
import { useChatProfile, useUserProfile } from "store/hooks";
import { convertNavigationParams } from "../../src/navigation-helper";
import {
  SettingsExternalItem,
  SettingsNavigationItem,
  SettingsRowItem,
} from "./components/settings-navigation-item";

export function AccountCategorySettings() {
  const { theme, zero: z } = useTheme();
  const { t } = useTranslation("settings");
  const network = useNetworkName();
  const { t: tn } = useTranslation();
  const logout = useStore((state) => state.logout);
  const chatProfile = useChatProfile();
  const userProfile = useUserProfile();
  const { currentColor, openModal, modal } = useNameColorPicker();

  const navigation = useNavigation();

  if (!userProfile) {
    // do a "log in to access this page, or go back to settings"
    return (
      <View
        style={[
          zero.layout.flex.align.center,
          zero.px[2],
          zero.gap.all[4],
          zero.mt[8],
        ]}
      >
        <View style={[zero.p[4], zero.r.full, z.bg.destructive]}>
          <X size={48} color={theme.colors.destructiveForeground} />
        </View>
        <Text size="lg">{tn("please-log-in-to-access-this-page")}</Text>
        <View>
          <Button
            width="min"
            variant="secondary"
            onPress={() => {
              const params = convertNavigationParams({
                screen: "MainSettings",
              });
              navigation.navigate(params.screen as any, params.params);
            }}
          >
            {tn("go-back")}
          </Button>
        </View>
      </View>
    );
  }

  let rgb =
    chatProfile.profile?.color &&
    `rgb(${chatProfile.profile?.color?.red},${chatProfile.profile?.color?.green},${chatProfile.profile?.color?.blue})`; // eslint-disable-line streamplace/no-token-literals -- dynamic name color

  return (
    <ScrollView contentInsetAdjustmentBehavior="automatic">
      <View style={[zero.layout.flex.align.center, zero.px[2]]}>
        <View style={{ paddingTop: 24, maxWidth: 500, width: "100%" }}>
          <View style={[zero.layout.flex.align.center, zero.pt[4], zero.pb[2]]}>
            {userProfile.avatar && (
              <LiquidGlassView
                interactive
                style={{
                  width: 80,
                  height: 80,
                  borderRadius: 40,
                  marginBottom: 12,
                }}
              >
                <Image
                  source={{ uri: userProfile.avatar }}
                  style={{
                    width: 80,
                    height: 80,
                    borderRadius: 40,
                  }}
                />
              </LiquidGlassView>
            )}
            <Text size="3xl" style={{ textAlign: "center" }}>
              {(() => {
                const handle = formatHandleWithAt(userProfile);
                const greeting = t("account-greeting", { handle });
                const parts = greeting.split(handle);
                return (
                  <>
                    {parts[0]}
                    <Text
                      size="3xl"
                      style={{
                        color:
                          rgb ||
                          "#bd6e86" /* eslint-disable-line streamplace/no-token-literals -- default name color */,
                      }}
                    >
                      {handle}
                    </Text>
                    {parts[1]}
                  </>
                );
              })()}
            </Text>
          </View>

          <MenuContainer>
            <MenuGroup>
              <SettingsExternalItem
                LeftIcon={Edit3}
                title={t("edit-profile-bluesky", { network })}
                link={`https://bsky.app/profile/${formatHandle(userProfile)}`}
              />
            </MenuGroup>

            {Platform.OS !== "web" && (
              <MenuGroup>
                <SettingsRowItem
                  onPress={() =>
                    navigation.navigate("MainTabs", {
                      screen: "HomeTab",
                      params: { screen: "UploadDrafts", initial: false },
                    })
                  }
                >
                  <View
                    style={[
                      zero.layout.flex.row,
                      zero.layout.flex.align.center,
                      zero.gap.all[3],
                    ]}
                  >
                    <Icon icon={FileVideo} color={theme.colors.text3} />
                    <Text>{t("video-drafts")}</Text>
                  </View>
                  <Icon icon={ChevronRight} color={theme.colors.text4} />
                </SettingsRowItem>
              </MenuGroup>
            )}

            <MenuGroup>
              <SettingsNavigationItem
                title={t("badges")}
                screen="BadgeSelection"
                icon={Award}
              />
            </MenuGroup>

            <MenuGroup>
              <SettingsRowItem onPress={openModal}>
                <View
                  style={{
                    flexDirection: "row",
                    alignItems: "center",
                    gap: 12,
                  }}
                >
                  <Palette size={20} color={currentColor} />
                  <Text size="lg">{t("change-name-color")}</Text>
                </View>
              </SettingsRowItem>
              <MenuSeparator />
              <SettingsRowItem
                onPress={() => {
                  logout();
                  // wait a bit to debounce
                  setTimeout(() => {
                    const params = convertNavigationParams({
                      screen: "MainSettings",
                    });
                    navigation.navigate(params.screen as any, params.params);
                  }, 100);
                }}
              >
                <View
                  style={{
                    flexDirection: "row",
                    alignItems: "center",
                    gap: 12,
                  }}
                >
                  <LogOut size={20} color={theme.colors.textMuted} />
                  <Text size="lg">{t("log-out")}</Text>
                </View>
              </SettingsRowItem>
            </MenuGroup>
          </MenuContainer>
        </View>
      </View>
      {modal}
    </ScrollView>
  );
}
