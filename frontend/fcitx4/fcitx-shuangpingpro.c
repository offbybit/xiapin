#include "../../include/shuangpingpro_bridge.h"

#include <fcitx-config/hotkey.h>
#include <fcitx-utils/utils.h>
#include <fcitx/candidate.h>
#include <fcitx/ime.h>
#include <fcitx/inputcontext.h>
#include <fcitx/instance.h>
#include <fcitx/keys.h>
#include <fcitx/ui.h>

#include <stdint.h>
#include <stdlib.h>
#include <string.h>

typedef struct _FcitxShuangPingPro {
    FcitxInstance* owner;
    uint64_t handle;
} FcitxShuangPingPro;

static uint32_t translate_fcitx4_mods(unsigned int state) {
    uint32_t mods = 0;
    if (state & FcitxKeyState_Shift)   mods |= SPP_MOD_SHIFT;
    if (state & FcitxKeyState_CapsLock) mods |= SPP_MOD_LOCK;
    if (state & FcitxKeyState_Ctrl)    mods |= SPP_MOD_CONTROL;
    if (state & FcitxKeyState_Alt)     mods |= SPP_MOD_ALT;
    if (state & FcitxKeyState_Super)   mods |= SPP_MOD_SUPER;
    return mods;
}

static void sync_surrounding_text(FcitxShuangPingPro* spp) {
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

static void clear_ui(FcitxShuangPingPro* spp) {
    FcitxInputState* input = FcitxInstanceGetInputState(spp->owner);
    FcitxInstanceCleanInputWindow(spp->owner);
    FcitxMessagesSetMessageCount(FcitxInputStateGetClientPreedit(input), 0);
    FcitxMessagesSetMessageCount(FcitxInputStateGetPreedit(input), 0);
    FcitxCandidateWordReset(FcitxInputStateGetCandidateList(input));
}

static INPUT_RETURN_VALUE spp_get_cand_word(void* arg, FcitxCandidateWord* candWord);

static void sync_ui_from_engine(FcitxShuangPingPro* spp) {
    FcitxInputState* input = FcitxInstanceGetInputState(spp->owner);
    FcitxInstanceCleanInputWindow(spp->owner);

    char preedit[512];
    char raw[512];
    int plen = spp_engine_copy_preedit(spp->handle, preedit, (int)sizeof(preedit));
    spp_engine_copy_raw_ascii(spp->handle, raw, (int)sizeof(raw));

    FcitxMessages* clientPreedit = FcitxInputStateGetClientPreedit(input);
    FcitxMessages* preeditMsg = FcitxInputStateGetPreedit(input);
    FcitxMessagesSetMessageCount(clientPreedit, 0);
    FcitxMessagesSetMessageCount(preeditMsg, 0);

    if (plen > 0) {
        FcitxMessagesAddMessageAtLast(clientPreedit, MSG_INPUT, "%s", preedit);
        FcitxMessagesAddMessageAtLast(preeditMsg, MSG_INPUT, "%s", preedit);
        FcitxInputStateSetClientCursorPos(input, plen);
        FcitxInputStateSetCursorPos(input, plen);
        FcitxInputStateSetShowCursor(input, true);
    } else {
        FcitxInputStateSetShowCursor(input, false);
    }

    FcitxCandidateWordList* candList = FcitxInputStateGetCandidateList(input);
    FcitxCandidateWordReset(candList);
    int pageSize = spp_engine_get_page_size(spp->handle);
    if (pageSize > 0) {
        FcitxCandidateWordSetPageSize(candList, pageSize);
    }

    int count = spp_engine_get_page_candidate_count(spp->handle);
    int cursorIdx = spp_engine_get_cursor_in_page(spp->handle);
    char cbuf[256];
    for (int i = 0; i < count; i++) {
        spp_engine_copy_page_candidate(spp->handle, i, cbuf, (int)sizeof(cbuf));
        FcitxCandidateWord cw;
        memset(&cw, 0, sizeof(cw));
        cw.callback = spp_get_cand_word;
        cw.owner = spp;
        cw.priv = (void*)(intptr_t)i;
        cw.strWord = strdup(cbuf);
        cw.wordType = (i == cursorIdx) ? MSG_FIRSTCAND : MSG_OTHER;
        FcitxCandidateWordAppend(candList, &cw);
    }

    FcitxUIUpdateInputWindow(spp->owner);
}

static INPUT_RETURN_VALUE apply_action(FcitxShuangPingPro* spp, int action) {
    if (action == SPP_ACTION_COMMIT) {
        char commitBuf[1024];
        int clen = spp_engine_copy_commit_text(spp->handle, commitBuf, (int)sizeof(commitBuf));
        FcitxInputContext* ic = FcitxInstanceGetCurrentIC(spp->owner);
        if (clen > 0 && ic != NULL) {
            FcitxInstanceCommitString(spp->owner, ic, commitBuf);
        }
        if (spp_engine_is_composing(spp->handle)) {
            sync_ui_from_engine(spp);
        } else {
            clear_ui(spp);
            FcitxUIUpdateInputWindow(spp->owner);
        }
        return IRV_DISPLAY_CANDWORDS;
    }
    if (action == SPP_ACTION_UPDATE) {
        sync_ui_from_engine(spp);
        return IRV_DISPLAY_CANDWORDS;
    }
    if (action == SPP_ACTION_NONE) {
        return IRV_DO_NOTHING;
    }
    return IRV_TO_PROCESS;
}

static INPUT_RETURN_VALUE spp_get_cand_word(void* arg, FcitxCandidateWord* candWord) {
    FcitxShuangPingPro* spp = (FcitxShuangPingPro*)arg;
    int idx = (int)(intptr_t)candWord->priv;
    int act = spp_engine_select_candidate(spp->handle, idx);
    return apply_action(spp, act);
}

static boolean spp_init_cb(void* arg) {
    FcitxShuangPingPro* spp = (FcitxShuangPingPro*)arg;
    FcitxInstanceSetContext(spp->owner, CONTEXT_IM_KEYBOARD_LAYOUT, "us");
    spp_engine_focus_in(spp->handle, "fcitx4");
    return true;
}

static void spp_reset_cb(void* arg) {
    FcitxShuangPingPro* spp = (FcitxShuangPingPro*)arg;
    spp_engine_reset(spp->handle);
    clear_ui(spp);
}

static INPUT_RETURN_VALUE spp_do_input_cb(void* arg, FcitxKeySym sym, unsigned int state) {
    FcitxShuangPingPro* spp = (FcitxShuangPingPro*)arg;
    sync_surrounding_text(spp);
    uint32_t mods = translate_fcitx4_mods(state);
    int act = spp_engine_process_key(spp->handle, (uint32_t)sym, 0, mods);
    return apply_action(spp, act);
}

static INPUT_RETURN_VALUE spp_get_cand_words_cb(void* arg) {
    FcitxShuangPingPro* spp = (FcitxShuangPingPro*)arg;
    sync_ui_from_engine(spp);
    return IRV_DISPLAY_CANDWORDS;
}

static void spp_save_cb(void* arg) {
    (void)arg;
}

static void spp_reload_config_cb(void* arg) {
    FcitxShuangPingPro* spp = (FcitxShuangPingPro*)arg;
    spp_engine_reload_config(spp->handle);
}

static void* spp_create(FcitxInstance* instance) {
    if (spp_global_init("", "", "") != 0) {
        return NULL;
    }
    uint64_t handle = spp_engine_create();
    if (handle == 0) {
        return NULL;
    }

    FcitxShuangPingPro* spp = (FcitxShuangPingPro*)fcitx_utils_malloc0(sizeof(FcitxShuangPingPro));
    spp->owner = instance;
    spp->handle = handle;

    FcitxInstanceRegisterIM(
        instance,
        spp,
        "shuangpingpro",
        "ShuangPingPro (双拼Pro)",
        "shuangpin",
        spp_init_cb,
        spp_reset_cb,
        spp_do_input_cb,
        spp_get_cand_words_cb,
        NULL,
        spp_save_cb,
        spp_reload_config_cb,
        NULL,
        5,
        "zh_CN"
    );
    return spp;
}

static void spp_destroy(void* arg) {
    FcitxShuangPingPro* spp = (FcitxShuangPingPro*)arg;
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

FCITX_EXPORT_API FcitxIMClass ime = {
    .Create = spp_create,
    .Destroy = spp_destroy
};

FCITX_EXPORT_API int ABI_VERSION = FCITX_ABI_VERSION;
