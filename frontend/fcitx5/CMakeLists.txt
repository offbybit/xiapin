cmake_minimum_required(VERSION 3.16)
project(fcitx5-xiapin VERSION 0.1.0 LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)

include(GNUInstallDirs)
find_package(Fcitx5Core REQUIRED)

set(SPP_ROOT "${CMAKE_CURRENT_SOURCE_DIR}/../..")
set(SPP_BRIDGE_LIB "${SPP_ROOT}/bin/libxiapin.so" CACHE FILEPATH "Path to libxiapin.so")

if(NOT EXISTS "${SPP_BRIDGE_LIB}")
    message(FATAL_ERROR "libxiapin.so not found at ${SPP_BRIDGE_LIB}. Run 'make cbridge' or 'make cbridge-gpt2' from repo root first.")
endif()

add_library(xiapin-fcitx5 MODULE
    xiapin.cpp
)
set_target_properties(xiapin-fcitx5 PROPERTIES
    PREFIX "lib"
    INSTALL_RPATH "$ENV{HOME}/.local/lib;${CMAKE_INSTALL_PREFIX}/lib"
    BUILD_WITH_INSTALL_RPATH TRUE
)
target_include_directories(xiapin-fcitx5 PRIVATE "${SPP_ROOT}/include")
target_link_libraries(xiapin-fcitx5 PRIVATE Fcitx5::Core "${SPP_BRIDGE_LIB}")

install(TARGETS xiapin-fcitx5 DESTINATION "${CMAKE_INSTALL_LIBDIR}/fcitx5")
install(FILES xiapin-addon.conf DESTINATION "${CMAKE_INSTALL_DATADIR}/fcitx5/addon" RENAME xiapin.conf)
install(FILES xiapin.conf DESTINATION "${CMAKE_INSTALL_DATADIR}/fcitx5/inputmethod" RENAME xiapin.conf)
