#include <pthread.h>
#include <stdatomic.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#else
#include <fcntl.h>
#include <sys/wait.h>
#include <unistd.h>
#endif

#include <jansson.h>
#include <obs-frontend-api.h>
#include <util/dstr.h>
#include <util/platform.h>
#include <util/threading.h>

#include "http.h"
#include "streamplace.h"

OBS_DECLARE_MODULE()

MODULE_EXPORT const char *obs_module_description(void)
{
	return "Streams to a Streamplace node as fragmented MP4 over HTTP";
}

/* OBS's Settings → Stream page only knows the rtmp-services service types, so a
 * third-party output is reached through a services.json entry whose "protocol"
 * this plugin registers: rtmp-services hides the entry unless the protocol is
 * registered, and the frontend starts whichever output registered it. OBS
 * applies "recommended" to the stream encoders: a segment is one GoP, so 1s
 * keyframes keep latency low, and B-frames force viewers onto HLS. */
static const char service_entry[] = "{"
				    "\"name\": \"Streamplace\","
				    "\"common\": true,"
				    "\"protocol\": \"" STREAMPLACE_PROTOCOL "\","
				    "\"more_info_link\": \"https://stream.place/about\","
				    "\"stream_key_link\": \"http://127.0.0.1:38080/desktop/obs\","
				    "\"servers\": [{\"name\": \"Local Streamplace node\", \"url\": \"http://127.0.0.1:39090\"}],"
				    "\"supported video codecs\": [\"h264\", \"av1\"],"
				    "\"supported audio codecs\": [\"aac\", \"opus\"],"
				    "\"recommended\": {\"keyint\": 1, \"bframes\": 0}"
				    "}";

/* OBS paths are UTF-8, which jansson's fopen can't open on Windows. */
static json_t *load_json(const char *path)
{
	FILE *file = path ? os_fopen(path, "rb") : NULL;
	if (!file)
		return NULL;
	json_t *json = json_loadf(file, 0, NULL);
	fclose(file);
	return json;
}

/* Adds the entry to rtmp-services' services.json in the user's config
 * directory, which it reads in preference to its bundled copy. When OBS's
 * service updater replaces that file, the next startup adds the entry again.
 * The file is edited with jansson, as rtmp-services reads it: obs_data drops
 * arrays of strings (every service's codec lists), so it can't round-trip it. */
static void install_service_entry(void)
{
	obs_module_t *rtmp_services = obs_get_module("rtmp-services");
	if (!rtmp_services) {
		do_log(LOG_WARNING, "rtmp-services is not loaded; Streamplace will not be listed in Settings");
		return;
	}

	char *config_dir = obs_module_get_config_path(rtmp_services, "");
	char *config_file = obs_module_get_config_path(rtmp_services, "services.json");
	char *bundled_file = obs_find_module_file(rtmp_services, "services.json");

	json_t *root = load_json(config_file);
	if (!root)
		root = load_json(bundled_file);

	json_t *services = json_object_get(root, "services");
	if (json_is_array(services)) {
		json_t *entry = json_loads(service_entry, 0, NULL);
		bool current = false;

		for (size_t i = json_array_size(services); i > 0; i--) {
			json_t *service = json_array_get(services, i - 1);
			const char *name = json_string_value(json_object_get(service, "name"));
			if (name && strcmp(name, "Streamplace") == 0) {
				if (json_equal(service, entry))
					current = true;
				else
					json_array_remove(services, i - 1);
			}
		}

		if (!current) {
			json_array_append(services, entry);
			os_mkdirs(config_dir);
			char *json = json_dumps(root, JSON_INDENT(4));
			if (json && os_quick_write_utf8_file_safe(config_file, json, strlen(json), false, ".tmp", NULL))
				do_log(LOG_INFO, "Added the Streamplace service to %s", config_file);
			else
				do_log(LOG_WARNING, "Could not write %s", config_file);
			free(json);
		}

		json_decref(entry);
	} else {
		do_log(LOG_WARNING, "Could not read rtmp-services' services.json");
	}

	json_decref(root);
	bfree(bundled_file);
	bfree(config_file);
	bfree(config_dir);
}

static float service_elapsed;
static atomic_bool service_pending;
static atomic_bool service_stopped;
static pthread_mutex_t desktop_launch_mutex;
static pthread_t desktop_launch_tid;
static bool desktop_launch_joinable;
static bool desktop_launch_running;

#ifdef _WIN32
static wchar_t *utf8_to_wide(const char *s)
{
	int len = MultiByteToWideChar(CP_UTF8, 0, s, -1, NULL, 0);
	if (len <= 0)
		return NULL;
	wchar_t *w = malloc((size_t)len * sizeof(wchar_t));
	if (!w)
		return NULL;
	if (MultiByteToWideChar(CP_UTF8, 0, s, -1, w, len) <= 0) {
		free(w);
		return NULL;
	}
	return w;
}

static bool win_file_exists(const char *path)
{
	wchar_t *w = utf8_to_wide(path);
	if (!w)
		return false;
	DWORD attrs = GetFileAttributesW(w);
	free(w);
	return attrs != INVALID_FILE_ATTRIBUTES && !(attrs & FILE_ATTRIBUTE_DIRECTORY);
}

static void append_win_arg(struct dstr *cmd, const char *arg)
{
	if (!dstr_is_empty(cmd))
		dstr_cat_ch(cmd, ' ');
	dstr_cat_ch(cmd, '"');
	size_t backslashes = 0;
	for (const char *p = arg; *p; p++) {
		if (*p == '\\') {
			backslashes++;
		} else if (*p == '"') {
			for (size_t i = 0; i < backslashes * 2 + 1; i++)
				dstr_cat_ch(cmd, '\\');
			dstr_cat_ch(cmd, '"');
			backslashes = 0;
		} else {
			for (size_t i = 0; i < backslashes; i++)
				dstr_cat_ch(cmd, '\\');
			backslashes = 0;
			dstr_cat_ch(cmd, *p);
		}
	}
	for (size_t i = 0; i < backslashes * 2; i++)
		dstr_cat_ch(cmd, '\\');
	dstr_cat_ch(cmd, '"');
}

static bool spawn_detached(const char *executable, const char *const *args, size_t nargs)
{
	if (!win_file_exists(executable))
		return false;
	struct dstr cmd = {0};
	append_win_arg(&cmd, executable);
	for (size_t i = 0; i < nargs; i++)
		append_win_arg(&cmd, args[i]);

	wchar_t *wcmd = utf8_to_wide(cmd.array);
	dstr_free(&cmd);
	if (!wcmd)
		return false;

	STARTUPINFOW si = {0};
	si.cb = sizeof(si);
	PROCESS_INFORMATION pi = {0};
	BOOL ok = CreateProcessW(NULL, wcmd, NULL, NULL, FALSE, DETACHED_PROCESS | CREATE_NO_WINDOW, NULL, NULL, &si,
				 &pi);
	free(wcmd);
	if (!ok) {
		do_log(LOG_WARNING, "Could not launch Streamplace Desktop (%s): error %lu", executable,
		       (unsigned long)GetLastError());
		return false;
	}
	CloseHandle(pi.hProcess);
	CloseHandle(pi.hThread);
	return true;
}
#else
static bool spawn_detached(const char *executable, const char *const *args, size_t nargs)
{
	if (access(executable, X_OK) != 0)
		return false;

	char **argv = calloc(nargs + 2, sizeof(char *));
	if (!argv)
		return false;
	argv[0] = (char *)executable;
	for (size_t i = 0; i < nargs; i++)
		argv[i + 1] = (char *)args[i];

	pid_t pid = fork();
	if (pid < 0) {
		free(argv);
		return false;
	}
	if (pid == 0) {
		setsid();
		pid_t grand = fork();
		if (grand == 0) {
			int devnull = open("/dev/null", O_RDWR);
			if (devnull >= 0) {
				if (dup2(devnull, STDIN_FILENO) < 0) {
				}
				if (dup2(devnull, STDOUT_FILENO) < 0) {
				}
				if (dup2(devnull, STDERR_FILENO) < 0) {
				}
				if (devnull > STDERR_FILENO)
					close(devnull);
			}
			execv(executable, argv);
			_exit(127);
		}
		_exit(0);
	}
	waitpid(pid, NULL, 0);
	free(argv);
	return true;
}
#endif

static bool launch_from_config(void)
{
	char *config_path = obs_module_get_config_path(obs_current_module(), "desktop.json");
	json_t *root = load_json(config_path);
	bfree(config_path);
	if (!root)
		return false;

	bool launched = false;
	const char *executable = json_string_value(json_object_get(root, "executable"));
	json_t *args_arr = json_object_get(root, "args");
	if (executable && *executable) {
		size_t nargs = json_is_array(args_arr) ? json_array_size(args_arr) : 0;
		const char **args = nargs ? calloc(nargs, sizeof(char *)) : NULL;
		size_t count = 0;
		if (args) {
			for (size_t i = 0; i < nargs; i++) {
				const char *v = json_string_value(json_array_get(args_arr, i));
				if (v)
					args[count++] = v;
			}
		}
		static const char *const default_args[] = {"--hidden"};
		const char *const *use_args = count > 0 ? args : default_args;
		size_t use_count = count > 0 ? count : 1;
		launched = spawn_detached(executable, use_args, use_count);
		if (launched)
			do_log(LOG_INFO, "Launched Streamplace Desktop hidden (%s)", executable);
		free(args);
	}
	json_decref(root);
	return launched;
}

static bool launch_from_default_path(void)
{
#ifdef _WIN32
	const char *local_app_data = getenv("LOCALAPPDATA");
	if (!local_app_data || !*local_app_data)
		return false;
	struct dstr path = {0};
	dstr_printf(&path, "%s\\streamplace_desktop\\Update.exe", local_app_data);
	static const char *const squirrel_args[] = {"--processStart", "Streamplace.exe", "--process-start-args",
						    "--hidden"};
	bool ok = spawn_detached(path.array, squirrel_args, 4);
	if (!ok) {
		dstr_printf(&path, "%s\\streamplace_desktop\\Streamplace.exe", local_app_data);
		static const char *const direct_args[] = {"--hidden"};
		ok = spawn_detached(path.array, direct_args, 1);
	}
	if (ok)
		do_log(LOG_INFO, "Launched Streamplace Desktop hidden (%s)", path.array);
	dstr_free(&path);
	return ok;
#elif defined(__APPLE__)
	static const char app_bin[] = "/Applications/Streamplace.app/Contents/MacOS/Streamplace";
	static const char *const direct_args[] = {"--hidden"};
	bool ok = spawn_detached(app_bin, direct_args, 1);
	if (ok)
		do_log(LOG_INFO, "Launched Streamplace Desktop hidden (%s)", app_bin);
	return ok;
#else
	return false;
#endif
}

bool sp_launch_desktop_hidden(const char *server_url)
{
	if (!http_is_loopback_url(server_url))
		return false;
	if (http_is_reachable(server_url, 500))
		return true;
	if (atomic_load(&service_stopped))
		return false;
	if (launch_from_config())
		return true;
	if (launch_from_default_path())
		return true;
	do_log(LOG_INFO, "Local Streamplace node at %s is not running and Streamplace Desktop path was not found",
	       server_url);
	return false;
}

static void *desktop_launch_thread(void *arg)
{
	char *server = arg;
	os_set_thread_name("streamplace-launch");
	if (!atomic_load(&service_stopped))
		sp_launch_desktop_hidden(server);
	free(server);
	pthread_mutex_lock(&desktop_launch_mutex);
	desktop_launch_running = false;
	pthread_mutex_unlock(&desktop_launch_mutex);
	return NULL;
}

static void maybe_launch_desktop(void *unused)
{
	UNUSED_PARAMETER(unused);
	if (atomic_load(&service_stopped))
		return;
	obs_service_t *service = obs_frontend_get_streaming_service();
	if (!service || strcmp(obs_service_get_id(service), "rtmp_common") != 0)
		return;
	obs_data_t *settings = obs_service_get_settings(service);
	bool is_streamplace = strcmp(obs_data_get_string(settings, "service"), "Streamplace") == 0;
	const char *server = obs_data_get_string(settings, "server");
	if (is_streamplace) {
		const char *target = (server && *server) ? server : "http://127.0.0.1:39090";
		if (http_is_loopback_url(target)) {
			pthread_mutex_lock(&desktop_launch_mutex);
			if (!atomic_load(&service_stopped) && !desktop_launch_running) {
				if (desktop_launch_joinable) {
					pthread_join(desktop_launch_tid, NULL);
					desktop_launch_joinable = false;
				}
				char *copy = strdup(target);
				if (copy) {
					desktop_launch_running = true;
					if (pthread_create(&desktop_launch_tid, NULL, desktop_launch_thread, copy) == 0) {
						desktop_launch_joinable = true;
					} else {
						desktop_launch_running = false;
						free(copy);
					}
				}
			}
			pthread_mutex_unlock(&desktop_launch_mutex);
		}
	}
	obs_data_release(settings);
}

/* OBS rejects an empty key before starting the output, even for local ingest. */
static void configure_service(void *unused)
{
	UNUSED_PARAMETER(unused);
	atomic_store(&service_pending, false);
	if (atomic_load(&service_stopped))
		return;

	/* The frontend owns this service; only its settings need releasing. */
	obs_service_t *service = obs_frontend_get_streaming_service();
	if (!service || strcmp(obs_service_get_id(service), "rtmp_common") != 0)
		return;
	obs_data_t *settings = obs_service_get_settings(service);
	if (strcmp(obs_data_get_string(settings, "service"), "Streamplace") == 0) {
		const char *key = obs_data_get_string(settings, "key");
		bool empty = !*key;
		/* Desktop writes its server with the placeholder; only older profiles move. */
		bool old_server = strcmp(key, "streamplace-desktop") != 0 &&
				  strcmp(obs_data_get_string(settings, "server"), "http://127.0.0.1:38080") == 0;
		if (empty)
			obs_data_set_string(settings, "key", "streamplace-desktop");
		if (old_server)
			obs_data_set_string(settings, "server", "http://127.0.0.1:39090");
		if (empty || old_server) {
			obs_service_update(service, settings);
			obs_frontend_save_streaming_service();
			if (empty)
				do_log(LOG_INFO, "Filled the Desktop placeholder stream key");
		}
	}
	obs_data_release(settings);
}

/* The video tick only schedules work; service updates run on the UI thread. */
static void service_tick(void *unused, float seconds)
{
	UNUSED_PARAMETER(unused);
	if (atomic_load(&service_stopped))
		return;
	service_elapsed += seconds;
	if (service_elapsed < 1.0f)
		return;
	service_elapsed = 0;
	if (!atomic_exchange(&service_pending, true))
		obs_queue_task(OBS_TASK_UI, configure_service, NULL, false);
}

static void service_event(enum obs_frontend_event event, void *unused)
{
	UNUSED_PARAMETER(unused);
	if (event == OBS_FRONTEND_EVENT_EXIT) {
		atomic_store(&service_stopped, true);
	} else if (event == OBS_FRONTEND_EVENT_FINISHED_LOADING || event == OBS_FRONTEND_EVENT_PROFILE_CHANGED) {
		obs_queue_task(OBS_TASK_UI, configure_service, NULL, false);
		obs_queue_task(OBS_TASK_UI, maybe_launch_desktop, NULL, false);
	}
}

bool obs_module_load(void)
{
	atomic_store(&service_stopped, false);
	desktop_launch_joinable = false;
	desktop_launch_running = false;
	pthread_mutex_init(&desktop_launch_mutex, NULL);
	http_init();
	obs_register_output(&streamplace_output_info);
	do_log(LOG_INFO, "loaded version %s", PLUGIN_VERSION);
	return true;
}

void obs_module_post_load(void)
{
	install_service_entry();
	obs_frontend_add_event_callback(service_event, NULL);
	obs_add_tick_callback(service_tick, NULL);
}

void obs_module_unload(void)
{
	pthread_t tid;
	bool join = false;

	atomic_store(&service_stopped, true);
	obs_remove_tick_callback(service_tick, NULL);
	obs_frontend_remove_event_callback(service_event, NULL);

	pthread_mutex_lock(&desktop_launch_mutex);
	if (desktop_launch_joinable) {
		tid = desktop_launch_tid;
		desktop_launch_joinable = false;
		join = true;
	}
	pthread_mutex_unlock(&desktop_launch_mutex);

	if (join)
		pthread_join(tid, NULL);
	pthread_mutex_destroy(&desktop_launch_mutex);
	http_free();
}
