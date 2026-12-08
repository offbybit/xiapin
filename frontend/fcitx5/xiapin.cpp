#include "xiapin.h"

#include "../../include/xiapin_bridge.h"

#include <fcitx-utils/key.h>
#include <fcitx/candidatelist.h>
#include <fcitx/inputcontext.h>
#include <fcitx/inputpanel.h>
#include <fcitx/text.h>

#include <string>
#include <utility>

namespace xiapin {

namespace {

uint32_t translateFcitx5Mods(fcitx::KeyStates states, bool isRelease) {
    uint32_t mods = 0;
    if (states.test(fcitx::KeyState::Shift))    mods |= SPP_MOD_SHIFT;
    if (states.test(fcitx::KeyState::CapsLock)) mods |= SPP_MOD_LOCK;
    if (states.test(fcitx::KeyState::Ctrl))     mods |= SPP_MOD_CONTROL;
    if (states.test(fcitx::KeyState::Alt))      mods |= SPP_MOD_ALT;
    if (states.test(fcitx::KeyState::Super))    mods |= SPP_MOD_SUPER;
    if (isRelease)                              mods |= SPP_MOD_RELEASE;
    return mods;
}

class XiaPinCandidateWord : public fcitx::CandidateWord {
public:
    XiaPinCandidateWord(XiaPinState* state, int pageIdx, std::string text)
        : fcitx::CandidateWord(fcitx::Text(std::move(text))),
          state_(state),
          pageIdx_(pageIdx) {}

    void select(fcitx::InputContext* /*ic*/) const override {
        if (state_) {
            state_->selectCandidate(pageIdx_);
        }
    }

private:
    XiaPinState* state_;
    int pageIdx_;
};

} // namespace

XiaPinState::XiaPinState(XiaPinEngine* engine, fcitx::InputContext* ic)
    : engine_(engine), ic_(ic) {
    handle_ = spp_engine_create();
}

XiaPinState::~XiaPinState() {
    if (handle_ != 0) {
        spp_engine_destroy(handle_);
        handle_ = 0;
    }
}

void XiaPinState::syncSurrounding() {
    if (!ic_ || handle_ == 0) {
        return;
    }
    if (!ic_->capabilityFlags().test(fcitx::CapabilityFlag::SurroundingText)) {
        return;
    }
    const auto& st = ic_->surroundingText();
    if (st.isValid()) {
        spp_engine_set_surrounding_text(
            handle_,
            st.text().c_str(),
            static_cast<int>(st.cursor()),
            static_cast<int>(st.anchor()));
    }
}

void XiaPinState::activate() {
    if (handle_ == 0) {
        handle_ = spp_engine_create();
    }
    if (handle_ != 0) {
        std::string prog = ic_ ? ic_->program() : "fcitx5";
        spp_engine_focus_in(handle_, prog.c_str());
    }
}

void XiaPinState::deactivate() {
    if (handle_ != 0) {
        spp_engine_focus_out(handle_);
    }
    clearUI();
}

void XiaPinState::reset() {
    if (handle_ != 0) {
        spp_engine_reset(handle_);
    }
    clearUI();
}

void XiaPinState::reloadConfig() {
    if (handle_ != 0) {
        spp_engine_reload_config(handle_);
    }
}

void XiaPinState::keyEvent(fcitx::KeyEvent& keyEvent) {
    if (handle_ == 0) {
        return;
    }
    syncSurrounding();
    uint32_t sym = static_cast<uint32_t>(keyEvent.rawKey().sym());
    uint32_t mods = translateFcitx5Mods(keyEvent.rawKey().states(), keyEvent.isRelease());
    int act = spp_engine_process_key(handle_, sym, 0, mods);
    if (act != SPP_ACTION_FORWARD) {
        keyEvent.filterAndAccept();
    }
    applyAction(act);
}

void XiaPinState::selectCandidate(int pageIndex) {
    if (handle_ == 0) {
        return;
    }
    int act = spp_engine_select_candidate(handle_, pageIndex);
    applyAction(act);
}

void XiaPinState::applyAction(int action) {
    if (!ic_) {
        return;
    }
    bool activeUI = spp_engine_is_composing(handle_) || (spp_engine_get_page_candidate_count(handle_) > 0);
    if (action == SPP_ACTION_COMMIT) {
        char commitBuf[1024];
        int clen = spp_engine_copy_commit_text(handle_, commitBuf, static_cast<int>(sizeof(commitBuf)));
        if (clen > 0) {
            ic_->commitString(std::string(commitBuf, static_cast<size_t>(clen)));
        }
        if (activeUI) {
            updateUI();
        } else {
            clearUI();
        }
        return;
    }
    if (action == SPP_ACTION_UPDATE) {
        if (activeUI) {
            updateUI();
        } else {
            clearUI();
        }
        return;
    }
    if (action == SPP_ACTION_FORWARD && !activeUI) {
        clearUI();
    }
}

void XiaPinState::clearUI() {
    if (!ic_) {
        return;
    }
    ic_->inputPanel().reset();
    ic_->updatePreedit();
    ic_->updateUserInterface(fcitx::UserInterfaceComponent::InputPanel);
}

void XiaPinState::updateUI() {
    if (!ic_ || handle_ == 0) {
        return;
    }
    auto& panel = ic_->inputPanel();
    panel.reset();

    char preedit[512];
    int plen = spp_engine_copy_preedit(handle_, preedit, static_cast<int>(sizeof(preedit)));
    int count = spp_engine_get_page_candidate_count(handle_);
    if (plen > 0) {
        fcitx::Text preText(std::string(preedit, static_cast<size_t>(plen)), fcitx::TextFormatFlag::Underline);
        preText.setCursor(plen);
        if (ic_->capabilityFlags().test(fcitx::CapabilityFlag::Preedit)) {
            panel.setClientPreedit(preText);
        } else {
            panel.setPreedit(preText);
        }
    } else if (count > 0) {
        char aux[128];
        int alen = spp_engine_copy_aux_text(handle_, aux, static_cast<int>(sizeof(aux)));
        if (alen > 0) {
            panel.setAuxUp(fcitx::Text(std::string(aux, static_cast<size_t>(alen))));
        }
    }

    if (count > 0) {
        auto candList = std::make_unique<fcitx::CommonCandidateList>();
        int pageSize = spp_engine_get_page_size(handle_);
        candList->setPageSize(pageSize > 0 ? pageSize : 5);
        candList->setLayoutHint(fcitx::CandidateLayoutHint::Horizontal);

        char cbuf[256];
        for (int i = 0; i < count; i++) {
            int clen = spp_engine_copy_page_candidate(handle_, i, cbuf, static_cast<int>(sizeof(cbuf)));
            std::string label = std::to_string(i + 1) + ". ";
            candList->append<XiaPinCandidateWord>(
                this, i, std::string(cbuf, clen > 0 ? static_cast<size_t>(clen) : 0));
            candList->setLabel(i, fcitx::Text(label));
        }

        int cursorIdx = spp_engine_get_cursor_in_page(handle_);
        if (cursorIdx >= 0 && cursorIdx < count) {
            candList->setGlobalCursorIndex(cursorIdx);
        }
        panel.setCandidateList(std::move(candList));
    }

    ic_->updatePreedit();
    ic_->updateUserInterface(fcitx::UserInterfaceComponent::InputPanel);
}

XiaPinEngine::XiaPinEngine(fcitx::Instance* instance)
    : instance_(instance),
      factory_([this](fcitx::InputContext& ic) {
          return new XiaPinState(this, &ic);
      }) {
    spp_global_init("", "", "");
    instance_->inputContextManager().registerProperty("xiapinState", &factory_);
}

XiaPinEngine::~XiaPinEngine() {
    spp_global_shutdown();
}

void XiaPinEngine::activate(const fcitx::InputMethodEntry&, fcitx::InputContextEvent& event) {
    auto* state = event.inputContext()->propertyFor(&factory_);
    state->activate();
}

void XiaPinEngine::deactivate(const fcitx::InputMethodEntry&, fcitx::InputContextEvent& event) {
    auto* state = event.inputContext()->propertyFor(&factory_);
    state->deactivate();
}

void XiaPinEngine::keyEvent(const fcitx::InputMethodEntry&, fcitx::KeyEvent& keyEvent) {
    auto* state = keyEvent.inputContext()->propertyFor(&factory_);
    state->keyEvent(keyEvent);
}

void XiaPinEngine::reset(const fcitx::InputMethodEntry&, fcitx::InputContextEvent& event) {
    auto* state = event.inputContext()->propertyFor(&factory_);
    state->reset();
}

void XiaPinEngine::reloadConfig() {
    instance_->inputContextManager().foreach([this](fcitx::InputContext* ic) {
        ic->propertyFor(&factory_)->reloadConfig();
        return true;
    });
}

std::string XiaPinEngine::subMode(const fcitx::InputMethodEntry&, fcitx::InputContext&) {
    return "虾拼";
}

std::string XiaPinEngine::subModeLabelImpl(const fcitx::InputMethodEntry&, fcitx::InputContext&) {
    return "虾";
}

} // namespace xiapin

FCITX_ADDON_FACTORY(xiapin::XiaPinFactory)
