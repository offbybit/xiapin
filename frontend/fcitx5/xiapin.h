#ifndef XIAPIN_FCITX5_H
#define XIAPIN_FCITX5_H

#include <fcitx/addonfactory.h>
#include <fcitx/addonmanager.h>
#include <fcitx/inputcontextproperty.h>
#include <fcitx/inputmethodengine.h>
#include <fcitx/instance.h>

#include <cstdint>
#include <memory>

namespace xiapin {

class XiaPinEngine;

class XiaPinState : public fcitx::InputContextProperty {
public:
    XiaPinState(XiaPinEngine* engine, fcitx::InputContext* ic);
    ~XiaPinState() override;

    void keyEvent(fcitx::KeyEvent& keyEvent);
    void selectCandidate(int pageIndex);
    void activate();
    void deactivate();
    void reset();
    void reloadConfig();

private:
    void syncSurrounding();
    void applyAction(int action);
    void updateUI();
    void clearUI();

    XiaPinEngine* engine_;
    fcitx::InputContext* ic_;
    uint64_t handle_{0};
};

class XiaPinEngine : public fcitx::InputMethodEngineV2 {
public:
    explicit XiaPinEngine(fcitx::Instance* instance);
    ~XiaPinEngine() override;

    void activate(const fcitx::InputMethodEntry& entry, fcitx::InputContextEvent& event) override;
    void deactivate(const fcitx::InputMethodEntry& entry, fcitx::InputContextEvent& event) override;
    void keyEvent(const fcitx::InputMethodEntry& entry, fcitx::KeyEvent& keyEvent) override;
    void reset(const fcitx::InputMethodEntry& entry, fcitx::InputContextEvent& event) override;
    void reloadConfig() override;
    std::string subMode(const fcitx::InputMethodEntry& entry, fcitx::InputContext& inputContext) override;
    std::string subModeLabelImpl(const fcitx::InputMethodEntry& entry, fcitx::InputContext& inputContext) override;

    fcitx::Instance* instance() const { return instance_; }

private:
    fcitx::Instance* instance_;
    fcitx::FactoryFor<XiaPinState> factory_;
};

class XiaPinFactory : public fcitx::AddonFactory {
public:
    fcitx::AddonInstance* create(fcitx::AddonManager* manager) override {
        return new XiaPinEngine(manager->instance());
    }
};

} // namespace xiapin

#endif // XIAPIN_FCITX5_H
