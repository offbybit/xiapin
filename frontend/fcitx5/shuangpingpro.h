#ifndef SHUANGPINGPRO_FCITX5_H
#define SHUANGPINGPRO_FCITX5_H

#include <fcitx/addonfactory.h>
#include <fcitx/addonmanager.h>
#include <fcitx/inputcontextproperty.h>
#include <fcitx/inputmethodengine.h>
#include <fcitx/instance.h>

#include <cstdint>
#include <memory>

namespace shuangpingpro {

class ShuangPingProEngine;

class ShuangPingProState : public fcitx::InputContextProperty {
public:
    ShuangPingProState(ShuangPingProEngine* engine, fcitx::InputContext* ic);
    ~ShuangPingProState() override;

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

    ShuangPingProEngine* engine_;
    fcitx::InputContext* ic_;
    uint64_t handle_{0};
};

class ShuangPingProEngine : public fcitx::InputMethodEngineV2 {
public:
    explicit ShuangPingProEngine(fcitx::Instance* instance);
    ~ShuangPingProEngine() override;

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
    fcitx::FactoryFor<ShuangPingProState> factory_;
};

class ShuangPingProFactory : public fcitx::AddonFactory {
public:
    fcitx::AddonInstance* create(fcitx::AddonManager* manager) override {
        return new ShuangPingProEngine(manager->instance());
    }
};

} // namespace shuangpingpro

#endif // SHUANGPINGPRO_FCITX5_H
