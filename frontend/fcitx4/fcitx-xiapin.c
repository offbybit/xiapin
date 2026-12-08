#define _POSIX_C_SOURCE 200809L

#include "../../include/xiapin_bridge.h"

#include <sys/types.h>
#include <fcitx/fcitx.h>
#include <fcitx-config/hotkey.h>
#include <fcitx-utils/utils.h>
#include <fcitx/candidate.h>
#include <fcitx/context.h>
#include <fcitx/frontend.h>
#include <fcitx/ime.h>
#include <fcitx/instance.h>
#include <fcitx/keys.h>
#include <fcitx/ui.h>

#include <stdint.h>
#include <stdlib.h>
#include <string.h>

typedef struct _FcitxXiaPin {
    FcitxInstance* owner;
    uint64_t handle;
    int ui_visible;
} FcitxXiaPin;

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
            FcitxMessagesAddMessageAtLast(auxUp, MSG_TIPS, "%s", aux);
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
        cw.wordType = (i == cursorIdx) ? MSG_FIRSTCAND : MSG_OTHER;
        FcitxCandidateWordAppend(candList, &cw);
    }

    spp->ui_visible = (plen > 0 || count > 0) ? 1 : 0;
    FcitxUIUpdateInputWindow(spp->owner);
}

static INPUT_RETURN_VALUE apply_action(FcitxXiaPin* spp, int action) {
    int activeUI = spp_engine_is_composing(spp->handle) || (spp_engine_get_page_candidate_count(spp->handle) > 0);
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
        return IRV_DO_NOTHING;
    }
    if (spp->ui_visible && !activeUI) {
        clear_ui(spp);
        FcitxUIUpdateInputWindow(spp->owner);
    }
    return IRV_TO_PROCESS;
}

static INPUT_RETURN_VALUE spp_get_cand_word(void* arg, FcitxCandidateWord* candWord) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    int idx = (candWord && candWord->priv) ? *(int*)candWord->priv : 0;
    int act = spp_engine_select_candidate(spp->handle, idx);
    return apply_action(spp, act);
}

static boolean spp_init_cb(void* arg) {
    FcitxXiaPin* spp = (FcitxXiaPin*)arg;
    FcitxInstanceSetContext(spp->owner, CONTEXT_IM_KEYBOARD_LAYOUT, "us");
    FcitxInputState* input = FcitxInstanceGetInputState(spp->owner);
    FcitxInputStateSetIsDoInputOnly(input, true);
    spp_engine_focus_in(spp->handle, "fcitx4");
    return true;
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

    FcitxXiaPin* spp = (FcitxXiaPin*)fcitx_utils_malloc0(sizeof(FcitxXiaPin));
    spp->owner = instance;
    spp->handle = handle;

    FcitxInstanceRegisterIM(
        instance,
        spp,
        "xiapin",
        "虾拼 (XiaPin)",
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

FCITX_DEFINE_PLUGIN(fcitx_xiapin, ime, FcitxIMClass) = {
    spp_create,
    spp_destroy
};
