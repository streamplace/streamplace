#pragma once

#include <obs-module.h>

/* The output protocol the plugin registers. The services.json entry names it,
 * so OBS lists that entry only while the plugin is loaded. */
#define STREAMPLACE_PROTOCOL "Streamplace"

#define do_log(level, format, ...) blog(level, "[obs-streamplace] " format, ##__VA_ARGS__)

extern struct obs_output_info streamplace_output_info;

/* Launches Streamplace Desktop hidden when server_url is a loopback node that
 * is not currently reachable. Safe to call from a background thread. */
bool sp_launch_desktop_hidden(const char *server_url);
