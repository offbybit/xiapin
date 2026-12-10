#ifndef XIAPIN_BRIDGE_H
#define XIAPIN_BRIDGE_H

#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

/* Action types returned in spp_action_t.action_type */
#define SPP_ACTION_NONE         0
#define SPP_ACTION_UPDATE       1
#define SPP_ACTION_COMMIT       2
#define SPP_ACTION_FORWARD      3
#define SPP_ACTION_MODE_CHANGED 4

/* Modifier bitmask matching core.Mod* */
#define SPP_MOD_SHIFT   (1u << 0)
#define SPP_MOD_LOCK    (1u << 1)
#define SPP_MOD_CONTROL (1u << 2)
#define SPP_MOD_ALT     (1u << 3)
#define SPP_MOD_SUPER   (1u << 4)
#define SPP_MOD_RELEASE (1u << 5)

/* Input / punctuation modes */
#define SPP_MODE_CHINESE 0
#define SPP_MODE_ENGLISH 1
#define SPP_PUNC_CHINESE 0
#define SPP_PUNC_ENGLISH 1

/* Candidate visual kinds (for color-coding AI-promoted and AI-predicted candidates) */
#define SPP_CAND_KIND_NORMAL      0
#define SPP_CAND_KIND_AI_RERANKED 1
#define SPP_CAND_KIND_AI_PREDICT  2

/*
 * Global runtime lifecycle (loads shared mmap dictionary + userdb + config once).
 * Any path parameter may be NULL or "" to use defaults (~/.config/xiapin/config.json,
 * ~/.local/share/xiapin/shuangpin.dict, ~/.local/share/xiapin).
 * Returns 0 on success, negative on error.
 */
int spp_global_init(const char* config_path, const char* dict_path, const char* userdb_dir);
void spp_global_shutdown(void);

/* Create/destroy an engine instance handle (>0 on success, 0 on error). */
uint64_t spp_engine_create(void);
void spp_engine_destroy(uint64_t handle);

/*
 * Process an X11 keysym event.
 * Returns action type (SPP_ACTION_*). Call spp_engine_get_* helpers on the same
 * handle before the next mutating call to read preedit/commit/candidates.
 */
int spp_engine_process_key(uint64_t handle, uint32_t keyval, uint32_t keycode, uint32_t modifiers);

/* Select candidate at 0-based page index. Returns action type (SPP_ACTION_*). */
int spp_engine_select_candidate(uint64_t handle, int page_index);

/* Focus, reset, and surrounding-text hooks. */
void spp_engine_focus_in(uint64_t handle, const char* client_id);
void spp_engine_focus_out(uint64_t handle);
void spp_engine_reset(uint64_t handle);
void spp_engine_set_surrounding_text(uint64_t handle, const char* text_utf8, int cursor_runes, int anchor_runes);

/* State & config helpers. */
int spp_engine_set_scheme(uint64_t handle, const char* scheme_name);
int spp_engine_reload_config(uint64_t handle);
int spp_engine_get_predict_enabled(uint64_t handle);
int spp_engine_set_predict_enabled(uint64_t handle, int enabled);
int spp_engine_set_predict_options(uint64_t handle, int enabled, int commit_on_space, int max_candidates);
int spp_engine_set_predict_select_modifier(uint64_t handle, const char* modifier);
int spp_engine_set_page_size(uint64_t handle, int page_size);
int64_t spp_engine_get_config_mtime(uint64_t handle);
int spp_engine_get_mode(uint64_t handle);
int spp_engine_toggle_mode(uint64_t handle);
int spp_engine_get_punc(uint64_t handle);
int spp_engine_is_composing(uint64_t handle);
int spp_engine_get_page_size(uint64_t handle);
int spp_engine_get_page_index(uint64_t handle);
int spp_engine_get_total_candidates(uint64_t handle);
int spp_engine_get_cursor_in_page(uint64_t handle);

/*
 * Copy UTF-8 strings from the last action into caller-supplied buffers (always NUL-terminated).
 * Returns byte length written (excluding NUL), or negative on invalid handle.
 */
int spp_engine_copy_commit_text(uint64_t handle, char* buf, int buf_cap);
int spp_engine_copy_preedit(uint64_t handle, char* buf, int buf_cap);
int spp_engine_copy_raw_ascii(uint64_t handle, char* buf, int buf_cap);
int spp_engine_copy_aux_text(uint64_t handle, char* buf, int buf_cap);
int spp_engine_get_page_candidate_count(uint64_t handle);
int spp_engine_copy_page_candidate(uint64_t handle, int idx_in_page, char* buf, int buf_cap);
int spp_engine_get_page_candidate_kind(uint64_t handle, int idx_in_page);

#ifdef __cplusplus
}
#endif

#endif /* XIAPIN_BRIDGE_H */
