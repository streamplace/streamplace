cmake_minimum_required(VERSION 3.10)
project(x265_wrapper LANGUAGES C CXX)

# x265 passes C/C++ flags via legacy add_definitions(), which leaks them into
# ASM_NASM compile flags under Meson's CMake backend.
macro(add_definitions)
  foreach(_item IN ITEMS ${ARGN})
    separate_arguments(_parts UNIX_COMMAND "${_item}")
    foreach(_arg IN LISTS _parts)
      if(_arg MATCHES "^[-/]D")
        _add_definitions("${_arg}")
      else()
        add_compile_options("$<$<NOT:$<COMPILE_LANGUAGE:ASM_NASM>>:${_arg}>")
      endif()
    endforeach()
  endforeach()
endmacro()

add_subdirectory(source)

# x265 puts x86_64 NASM defines and include dir in CMAKE_ASM_NASM_COMPILE_OBJECT,
# which Meson's CMake FileAPI translator ignores. Mirror them onto the target.
if(TARGET common)
  get_directory_property(_x265_defs DIRECTORY source COMPILE_DEFINITIONS)
  if("ENABLE_ASSEMBLY" IN_LIST _x265_defs AND "X86_64=1" IN_LIST _x265_defs)
    target_include_directories(common PRIVATE "${CMAKE_CURRENT_SOURCE_DIR}/source/common/x86")
    target_compile_definitions(common PRIVATE
      $<$<COMPILE_LANGUAGE:ASM_NASM>:ARCH_X86_64=1>
      $<$<COMPILE_LANGUAGE:ASM_NASM>:BIT_DEPTH=8>
      $<$<COMPILE_LANGUAGE:ASM_NASM>:HAVE_ALIGNED_STACK=1>
    )
    if(APPLE)
      target_compile_definitions(common PRIVATE $<$<COMPILE_LANGUAGE:ASM_NASM>:PREFIX>)
    endif()
  endif()
endif()
