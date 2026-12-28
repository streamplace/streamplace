import type { LinkParams } from "components/aqlink";

const SETTINGS_SCREENS = [
  "MainSettings",
  "AboutCategory",
  "AccountCategory",
  "BackupSettings",
  "StreamingCategory",
  "WebhooksSettings",
  "RecommendationsSettings",
  "PrivacyCategory",
  "DanmuCategory",
  "CaptionsCategory",
  "AdvancedCategory",
  "LanguagesCategory",
  "MultistreamCategory",
  "KeyManagement",
  "BadgeSelection",
  "BadgeIssuer",
  "BrandingAdmin",
  "AccessAdmin",
];

// Screens that are in the HomeTab stack
const HOME_TAB_SCREENS = [
  "HomeMain",
  "Download",
  "LiveDashboard",
  "Login",
  "Multi",
  "Support",
  "Upload",
  "UploadVideo",
  "UploadDrafts",
  "UploadLivestreams",
  "UploadVideos",
];

// Screens that live in the VideosTab stack
const VIDEOS_TAB_SCREENS = ["VideoList", "UserVideoList"];

// Screens at root stack level (need special navigation from nested navigators)
export const ROOT_SCREENS = [
  "Stream",
  "MobileGoLive",
  "AppReturn",
  "PopoutChat",
  "Embed",
  "InfoWidgetEmbed",
  "DanmuOBS",
  "Video",
  "Vod",
  "VodEmbed",
];

/**
 * Converts navigation params to nested tab structure.
 * Most screens are inside HomeTab or SettingsTab, only full-screen experiences like
 * Stream and MobileGoLive are at root stack level.
 */
export function convertNavigationParams(to: LinkParams): LinkParams {
  // Handle settings screens - nest them in SettingsTab
  if (SETTINGS_SCREENS.includes(to.screen)) {
    return {
      screen: "MainTabs",
      params: {
        screen: "SettingsTab",
        params: {
          screen: to.screen,
          params: to.params,
        },
      },
    };
  }

  // Handle screens that are in HomeTab
  if (HOME_TAB_SCREENS.includes(to.screen)) {
    return {
      screen: "MainTabs",
      params: {
        screen: "HomeTab",
        params: {
          screen: to.screen,
          params: to.params,
        },
      },
    };
  }

  // Handle screens that are in VideosTab
  if (VIDEOS_TAB_SCREENS.includes(to.screen)) {
    return {
      screen: "MainTabs",
      params: {
        screen: "VideosTab",
        params: {
          screen: to.screen,
          params: to.params,
        },
      },
    };
  }

  if (to.screen === "Search") {
    return {
      screen: "MainTabs",
      params: {
        screen: "SearchTab",
        params: {
          screen: to.screen,
          params: to.params,
        },
      },
    };
  }

  // GoLiveTab
  if (to.screen === "GoLiveTab") {
    return {
      screen: "MainTabs",
      params: {
        screen: "GoLiveTab",
      },
    };
  }

  // All other screens (Stream, MobileGoLive, embeds, etc.) are at root stack level
  return to;
}
