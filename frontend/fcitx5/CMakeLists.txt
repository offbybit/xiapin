cmake_minimum_required(VERSION 3.16)
project(fcitx5-shuangpingpro VERSION 0.1.0 LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)

include(GNUInstallDirs)
find_package(Fcitx5Core REQUIRED)

set(SPP_ROOT "${CMAKE_CURRENT_SOURCE_DIR}/../..")
set(SPP_BRIDGE_LIB "${SPP_ROOT}/bin/libshuangpingpro.so" CACHE FILEPATH "Path to libshuangpingpro.so")

if(NOT EXISTS "${SPP_BRIDGE_LIB}")
    message(FATAL_ERROR "libshuangpingpro.so not found at ${SPP_BRIDGE_LIB}. Run 'make cbridge' or 'make cbridge-gpt2' from repo root first.")
endif()

add_library(shuangpingpro-fcitx5 MODULE
    shuangpingpro.cpp
)
set_target_properties(shuangpingpro-fcitx5 PROPERTIES
    PREFIX "lib"
    INSTALL_RPATH "$ENV{HOME}/.local/lib;${CMAKE_INSTALL_PREFIX}/lib"
    BUILD_WITH_INSTALL_RPATH TRUE
)
target_include_directories(shuangpingpro-fcitx5 PRIVATE "${SPP_ROOT}/include")
target_link_libraries(shuangpingpro-fcitx5 PRIVATE Fcitx5::Core "${SPP_BRIDGE_LIB}")

install(TARGETS shuangpingpro-fcitx5 DESTINATION "${CMAKE_INSTALL_LIBDIR}/fcitx5")
install(FILES shuangpingpro-addon.conf DESTINATION "${CMAKE_INSTALL_DATADIR}/fcitx5/addon" RENAME shuangpingpro.conf)
install(FILES shuangpingpro.conf DESTINATION "${CMAKE_INSTALL_DATADIR}/fcitx5/inputmethod" RENAME shuangpingpro.conf)
