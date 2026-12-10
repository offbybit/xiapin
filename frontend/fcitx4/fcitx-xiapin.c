#define _POSIX_C_SOURCE 200809L

#include "../../include/xiapin_bridge.h"

#include <sys/stat.h>
#include <sys/types.h>
#include <fcitx/fcitx.h>
#include <fcitx-config/fcitx-config.h>
#include <fcitx-config/hotkey.h>
#include <fcitx-config/xdg.h>
#include <fcitx-utils/utils.h>
#include <fcitx/candidate.h>
#include <fcitx/context.h>
#include <fcitx/frontend.h>
#include <fcitx/ime.h>
#include <fcitx/instance.h>
#include <fcitx/keys.h>
#include <fcitx/ui.h>

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

typedef struct _FcitxXiaPinConfig {
    FcitxGenericConfig gconfig;
    int pageSize;
    boolean predictEnabled;
    boolean commitOnSpace;
    int maxCandidates;
    int selectModifier;
} FcitxXiaPinConfig;

CONFIG_BINDING_BEGIN(FcitxXiaPinConfig)
CONFIG_BINDING_REGISTER("General", "PageSize", pageSize)
CONFIG_BINDING_REGISTER("Predict", "Enabled", predictEnabled)
CONFIG_BINDING_REGISTER("Predict", "CommitOnSpace", commitOnSpace)
CONFIG_BINDING_REGISTER("Predict", "MaxCandidates", maxCandidates)
CONFIG_BINDING_REGISTER("Predict", "SelectModifier", selectModifier)
CONFIG_BINDING_END()

CONFIG_DESC_DEFINE(get_xiapin_config_desc, "fcitx-xiapin.desc")

typedef struct _FcitxXiaPin {
    FcitxInstance* owner;
    uint64_t handle;
    int ui_visible;
    int last_mode;
} FcitxXiaPin;

static void sync_mode_status(FcitxXiaPin* spp) {
    if (!spp || spp->handle == 0) {
        return;
    }
    int mode = spp_engine_get_mode(spp->handle);
    spp->last_mode = mode;
    if (mode == SPP_MODE_CHINESE) {
        FcitxUISetStatusString(spp->owner, "xiapin-mode", "中", "中文模式 (Shift 切换中/英)");
    } else {
        FcitxUISetStatusString(spp->owner, "xiapin-mode", "英", "英文模式 (Shift 切换中/英)");
    }
    FcitxUIRefreshStatus(spp->owner, "xiapin-mode");
}

static void sync_fcitx_config_if_newer(FcitxXiaPin* spp) {
    if (!spp || spp->handle == 0) {
        return;
    }
    FcitxConfigFileDesc* desc = get_xiapin_config_desc();
    if (!desc) {
        return;
    }
    char* fpath = NULL;
    FILE* fp = FcitxXDGGetFileUserWithPrefix("conf", "fcitx-xiapin.config", "r", &fpath);
    if (!fp) {
        if (fpath) free(fpath);
        return;
    }
    int should_apply = 1;
    if (fpath) {
        struct stat st;
        if (stat(fpath, &st) == 0) {
            int64_t json_mtime = spp_engine_get_config_mtime(spp->handle);
            if (json_mtime > 0 && (int64_t)st.st_mtime < json_mtime) {
                should_apply = 0;
            }
        }
        free(fpath);
    }
    if (should_apply) {
        FcitxConfigFile* cfile = FcitxConfigParseConfigFileFp(fp, desc);
        if (cfile) {
            FcitxXiaPinConfig cfg;
            memset(&cfg, 0, sizeof(cfg));
            FcitxXiaPinConfigConfigBind(&cfg, cfile, desc);
            FcitxConfigBindSync((FcitxGenericConfig*)&cfg);
            if (cfg.pageSize >= 1 && cfg.pageSize <= 10) {
                spp_engine_set_page_size(spp->handle, cfg.pageSize);
            }
            spp_engine_set_predict_options(
                spp->handle,
                cfg.predictEnabled ? 1 : 0,
                cfg.commitOnSpace ? 1 : 0,
                cfg.maxCandidates
            );
            const char* selMod = "alt";
            if (cfg.selectModifier == 1) {
                selMod = "ctrl";
            } else if (cfg.selectModifier == 2) {
                selMod = "none";
            }
            spp_engine_set_predict_select_modifier(spp->handle, selMod);
            FcitxConfigFree((FcitxGenericConfig*)&cfg);
        }
    }
    fclose(fp);
}

static uint32_t translate_fcitx4_mods(unsigned int state) {
    uint32_t mods = 0;
    if (state & FcitxKeyState_Shift)   mods |= SPP_MOD_SHIFT;
    if (state & FcitxKeyState_CapsLock) mods |= SPP_MOD_LOCK;
    if (state & FcitxKeyState_Ctrl)    mods |= SPP_MOD_CONTROL;
    if (state & FcitxKeyState_Alt)     mods |= SPP_MOD_ALT;
    if (state & FcitxKeyState_Super)   mods |= SPP_MOD_SUPER;
    return mods;
}

static void sync_surrounding_text(FcitxXiaPin* spp) {
    FcitxInputContext* ic = FcitxInstanceGetCurrentIC(spp->owner);
    if (!ic) {
        return;
    }
    char* text = NULL;
    unsigned int cursor = 0;
    unsigned int anchor = 0;
    if (FcitxInstanceGetSurroundingText(spp->owner, ic, &text, &cursor, &anchor)) {
        if (text != NULL) {
            spp_engine_set_surrounding_text(spp->handle, text, (int)cursor, (int)anchor);
            free(text);
        }
    }
}

static void clear_ui(FcitxXiaPin* spp) {
    FcitxInputState* input = FcitxInstanceGetInputState(spp->owner);
    FcitxInstanceCleanInputWindow(spp->owner);
    FcitxInputStateSetIsInRemind(input, false);
    FcitxMessagesSetMessageCount(FcitxInputStateGetClientPreedit(input), 0);
    FcitxMessagesSetMessageCount(FcitxInputStateGetPreedit(input), 0);
    FcitxMessagesSetMessageCount(FcitxInputStateGetAuxUp(input), 0);
    FcitxCandidateWordReset(FcitxInputStateGetCandidateList(input));
    FcitxUICloseInputWindow(spp->owner);
    spp->ui_visible = 0;
}

static INPUT_RETURN_VALUE spp_get_cand_word(void* arg, FcitxCandidateWord* candWord);
static void sync_ui_from_engine(FcitxXiaPin* spp);

static boolean spp_paging_cb(void* arg, boolean prev) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    if (!spp || spp->handle == 0) {
        return false;
    }
    uint32_t keyval = prev ? 0xFF55u : 0xFF56u; /* Page_Up / Page_Down */
    int act = spp_engine_process_key(spp->handle, keyval, 0, 0);
    if (act == SPP_ACTION_UPDATE) {
        sync_ui_from_engine(spp);
        return true;
    }
    return false;
}

static void sync_ui_from_engine(FcitxXiaPin* spp) {
    FcitxInputState* input = FcitxInstanceGetInputState(spp->owner);
    FcitxInstanceCleanInputWindow(spp->owner);

    char preedit[512];
    char raw[512];
    char aux[128];
    int plen = spp_engine_copy_preedit(spp->handle, preedit, (int)sizeof(preedit));
    spp_engine_copy_raw_ascii(spp->handle, raw, (int)sizeof(raw));
    int alen = spp_engine_copy_aux_text(spp->handle, aux, (int)sizeof(aux));

    FcitxMessages* clientPreedit = FcitxInputStateGetClientPreedit(input);
    FcitxMessages* preeditMsg = FcitxInputStateGetPreedit(input);
    FcitxMessages* auxUp = FcitxInputStateGetAuxUp(input);
    FcitxMessagesSetMessageCount(clientPreedit, 0);
    FcitxMessagesSetMessageCount(preeditMsg, 0);
    FcitxMessagesSetMessageCount(auxUp, 0);

    int count = spp_engine_get_page_candidate_count(spp->handle);

    if (plen > 0) {
        FcitxInputStateSetIsInRemind(input, false);
        FcitxMessagesAddMessageAtLast(clientPreedit, MSG_INPUT, "%s", preedit);
        FcitxMessagesAddMessageAtLast(preeditMsg, MSG_INPUT, "%s", preedit);
        FcitxInputStateSetClientCursorPos(input, plen);
        FcitxInputStateSetCursorPos(input, plen);
        FcitxInputStateSetShowCursor(input, true);
    } else if (count > 0) {
        /* Contextual AI prediction popup: empty client preedit + tiny icon indicator */
        FcitxInputStateSetIsInRemind(input, true);
        FcitxInputStateSetShowCursor(input, false);
        if (alen > 0) {
            FcitxMessagesAddMessageAtLast(auxUp, MSG_USERPHR, "%s", aux);
        }
    } else {
        FcitxInputStateSetIsInRemind(input, false);
        FcitxInputStateSetShowCursor(input, false);
    }

    FcitxCandidateWordList* candList = FcitxInputStateGetCandidateList(input);
    FcitxCandidateWordReset(candList);
    FcitxCandidateWordSetChoose(candList, "1234567890");
    int pageSize = spp_engine_get_page_size(spp->handle);
    if (pageSize > 0) {
        FcitxCandidateWordSetPageSize(candList, pageSize);
    }

    int pageIdx = spp_engine_get_page_index(spp->handle);
    int totalCands = spp_engine_get_total_candidates(spp->handle);
    boolean hasPrev = (pageIdx > 0) ? true : false;
    boolean hasNext = (pageSize > 0 && (pageIdx + 1) * pageSize < totalCands) ? true : false;
    FcitxCandidateWordSetOverridePaging(candList, hasPrev, hasNext, spp_paging_cb, spp, NULL);

    int cursorIdx = spp_engine_get_cursor_in_page(spp->handle);
    char cbuf[256];
    for (int i = 0; i < count; i++) {
        spp_engine_copy_page_candidate(spp->handle, i, cbuf, (int)sizeof(cbuf));
        int* idxPtr = (int*)fcitx_utils_malloc0(sizeof(int));
        *idxPtr = i;
        FcitxCandidateWord cw;
        memset(&cw, 0, sizeof(cw));
        cw.callback = spp_get_cand_word;
        cw.owner = spp;
        cw.priv = idxPtr;
        cw.strWord = strdup(cbuf);
        int kind = spp_engine_get_page_candidate_kind(spp->handle, i);
        if (kind == SPP_CAND_KIND_AI_PREDICT) {
            cw.wordType = (i == cursorIdx) ? MSG_FIRSTCAND : MSG_USERPHR;
        } else if (kind == SPP_CAND_KIND_AI_RERANKED) {
            cw.wordType = (i == cursorIdx) ? MSG_FIRSTCAND : MSG_USERPHR;
            cw.strExtra = strdup("✦");
            cw.extraType = MSG_USERPHR;
        } else {
            cw.wordType = (i == cursorIdx) ? MSG_FIRSTCAND : MSG_OTHER;
        }
        FcitxCandidateWordAppend(candList, &cw);
    }

    spp->ui_visible = (plen > 0 || count > 0) ? 1 : 0;
    FcitxUIUpdateInputWindow(spp->owner);
}

static INPUT_RETURN_VALUE apply_action_ex(FcitxXiaPin* spp, int action, int is_release) {
    int activeUI = spp_engine_is_composing(spp->handle) || (spp_engine_get_page_candidate_count(spp->handle) > 0);
    int curMode = spp_engine_get_mode(spp->handle);
    int modeChanged = (curMode != spp->last_mode);
    if (modeChanged) {
        sync_mode_status(spp);
    }
    if (action == SPP_ACTION_COMMIT) {
        char commitBuf[1024];
        int clen = spp_engine_copy_commit_text(spp->handle, commitBuf, (int)sizeof(commitBuf));
        FcitxInputContext* ic = FcitxInstanceGetCurrentIC(spp->owner);
        if (clen > 0 && ic != NULL) {
            FcitxInstanceCommitString(spp->owner, ic, commitBuf);
        }
        if (activeUI) {
            sync_ui_from_engine(spp);
        } else {
            clear_ui(spp);
            FcitxUIUpdateInputWindow(spp->owner);
        }
        if (is_release) {
            return (INPUT_RETURN_VALUE)(IRV_FLAG_FORWARD_KEY | IRV_FLAG_UPDATE_INPUT_WINDOW);
        }
        return IRV_DISPLAY_MESSAGE;
    }
    if (action == SPP_ACTION_MODE_CHANGED) {
        if (!modeChanged) {
            sync_mode_status(spp);
        }
        if (activeUI) {
            sync_ui_from_engine(spp);
        } else if (spp->ui_visible) {
            clear_ui(spp);
            FcitxUIUpdateInputWindow(spp->owner);
        }
        if (is_release) {
            return (INPUT_RETURN_VALUE)(IRV_FLAG_FORWARD_KEY | IRV_FLAG_UPDATE_INPUT_WINDOW);
        }
        return IRV_DISPLAY_MESSAGE;
    }
    if (action == SPP_ACTION_UPDATE) {
        if (activeUI) {
            sync_ui_from_engine(spp);
        } else {
            clear_ui(spp);
            FcitxUIUpdateInputWindow(spp->owner);
        }
        return IRV_DISPLAY_MESSAGE;
    }
    if (action == SPP_ACTION_NONE) {
        if (is_release) {
            return IRV_TO_PROCESS;
        }
        return IRV_DO_NOTHING;
    }
    if (spp->ui_visible && !activeUI) {
        clear_ui(spp);
        FcitxUIUpdateInputWindow(spp->owner);
    }
    return IRV_TO_PROCESS;
}

static INPUT_RETURN_VALUE apply_action(FcitxXiaPin* spp, int action) {
    return apply_action_ex(spp, action, 0);
}

static INPUT_RETURN_VALUE spp_get_cand_word(void* arg, FcitxCandidateWord* candWord) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    int idx = (candWord && candWord->priv) ? *(int*)candWord->priv : 0;
    int act = spp_engine_select_candidate(spp->handle, idx);
    return apply_action(spp, act);
}

static void spp_toggle_predict_cb(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    if (!spp || spp->handle == 0) {
        return;
    }
    int next = spp_engine_get_predict_enabled(spp->handle) ? 0 : 1;
    spp_engine_set_predict_enabled(spp->handle, next);
    if (!next && !spp_engine_is_composing(spp->handle) && spp->ui_visible) {
        clear_ui(spp);
        FcitxUIUpdateInputWindow(spp->owner);
    }
    FcitxUIRefreshStatus(spp->owner, "xiapin-predict");
}

static boolean spp_get_predict_cb(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    if (!spp || spp->handle == 0) {
        return false;
    }
    return spp_engine_get_predict_enabled(spp->handle) != 0;
}

static void spp_toggle_mode_cb(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    if (!spp || spp->handle == 0) {
        return;
    }
    int act = spp_engine_toggle_mode(spp->handle);
    (void)apply_action_ex(spp, act, 0);
}

static boolean spp_get_mode_cb(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    if (!spp || spp->handle == 0) {
        return true;
    }
    return spp_engine_get_mode(spp->handle) == SPP_MODE_CHINESE;
}

static const char* spp_get_sub_mode_name_cb(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    if (!spp || spp->handle == 0) {
        return "中";
    }
    return (spp_engine_get_mode(spp->handle) == SPP_MODE_CHINESE) ? "中" : "英";
}

static boolean spp_init_cb(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    FcitxInstanceSetContext(spp->owner, CONTEXT_IM_KEYBOARD_LAYOUT, "us");
    FcitxInputState* input = FcitxInstanceGetInputState(spp->owner);
    FcitxInputStateSetIsDoInputOnly(input, true);
    FcitxUISetStatusVisable(spp->owner, "xiapin-mode", true);
    sync_mode_status(spp);
    FcitxUISetStatusVisable(spp->owner, "xiapin-predict", true);
    FcitxUIRefreshStatus(spp->owner, "xiapin-predict");
    spp_engine_focus_in(spp->handle, "fcitx4");
    return true;
}

static void spp_on_close_cb(void* arg, FcitxIMCloseEventType event) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    if (!spp) {
        return;
    }
    if (event == CET_SwitchIM) {
        FcitxUISetStatusVisable(spp->owner, "xiapin-mode", false);
        FcitxUISetStatusVisable(spp->owner, "xiapin-predict", false);
    }
}

static void spp_reset_cb(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    spp_engine_reset(spp->handle);
    clear_ui(spp);
}

static INPUT_RETURN_VALUE spp_do_input_cb(void* arg, FcitxKeySym sym, unsigned int state) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    FcitxInputState* input = FcitxInstanceGetInputState(spp->owner);
    FcitxInputStateSetIsDoInputOnly(input, true);
    sync_surrounding_text(spp);
    uint32_t mods = translate_fcitx4_mods(state);
    int act = spp_engine_process_key(spp->handle, (uint32_t)sym, 0, mods);
    return apply_action(spp, act);
}

static INPUT_RETURN_VALUE spp_do_release_input_cb(void* arg, FcitxKeySym sym, unsigned int state) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    if (!spp || spp->handle == 0) {
        return IRV_TO_PROCESS;
    }
    uint32_t mods = translate_fcitx4_mods(state) | SPP_MOD_RELEASE;
    int act = spp_engine_process_key(spp->handle, (uint32_t)sym, 0, mods);
    return apply_action_ex(spp, act, 1);
}

static INPUT_RETURN_VALUE spp_get_cand_words_cb(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    sync_ui_from_engine(spp);
    return IRV_DISPLAY_CANDWORDS;
}

static void spp_save_cb(void* arg) {
    (void)arg;
}

static void spp_reload_config_cb(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    if (!spp || spp->handle == 0) {
        return;
    }
    spp_engine_reload_config(spp->handle);
    sync_fcitx_config_if_newer(spp);
    if (!spp_engine_get_predict_enabled(spp->handle) && !spp_engine_is_composing(spp->handle) && spp->ui_visible) {
        clear_ui(spp);
        FcitxUIUpdateInputWindow(spp->owner);
    }
    FcitxUIRefreshStatus(spp->owner, "xiapin-predict");
}

static void* spp_create(FcitxInstance* instance) {
    if (spp_global_init("", "", "") != 0) {
        return NULL;
    }
    uint64_t handle = spp_engine_create();
    if (handle == 0) {
        return NULL;
    }

    FcitxXiaPin* spp = (FcitxXiaPin*)fcitx_utils_malloc0(sizeof(FcitxXiaPin));
    spp->owner = instance;
    spp->handle = handle;
    spp->last_mode = spp_engine_get_mode(handle);

    sync_fcitx_config_if_newer(spp);

    FcitxUIRegisterStatus(
        instance,
        spp,
        "xiapin-mode",
        "中",
        "中文模式 (Shift 切换中/英)",
        spp_toggle_mode_cb,
        spp_get_mode_cb
    );
    FcitxUISetStatusVisable(instance, "xiapin-mode", false);

    FcitxUIRegisterStatus(
        instance,
        spp,
        "xiapin-predict",
        "联想",
        "智能联想",
        spp_toggle_predict_cb,
        spp_get_predict_cb
    );
    FcitxUISetStatusVisable(instance, "xiapin-predict", false);

    FcitxIMIFace iface;
    memset(&iface, 0, sizeof(iface));
    iface.Init = spp_init_cb;
    iface.ResetIM = spp_reset_cb;
    iface.DoInput = spp_do_input_cb;
    iface.DoReleaseInput = spp_do_release_input_cb;
    iface.GetCandWords = spp_get_cand_words_cb;
    iface.Save = spp_save_cb;
    iface.ReloadConfig = spp_reload_config_cb;
    iface.OnClose = spp_on_close_cb;
    iface.GetSubModeName = spp_get_sub_mode_name_cb;

    FcitxInstanceRegisterIMv2(
        instance,
        spp,
        "xiapin",
        "虾拼 (XiaPin)",
        "shuangpin",
        iface,
        5,
        "zh_CN"
    );
    return spp;
}

static void spp_destroy(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    if (!spp) {
        return;
    }
    if (spp->handle != 0) {
        spp_engine_destroy(spp->handle);
        spp->handle = 0;
    }
    free(spp);
    spp_global_shutdown();
}

FCITX_DEFINE_PLUGIN(fcitx_xiapin, ime2, FcitxIMClass2) = {
    spp_create,
    spp_destroy,
    spp_reload_config_cb,
    NULL,
    NULL,
    NULL,
    NULL,
    NULL
};
