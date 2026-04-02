(module
 (import "env" "log" (func $log (param i32 i32)))
 (memory 1 1)
 (data (i32.const 0) "hello")
 (export "log" (func $log))
 (func (export "run")
   i32.const 0 i32.const 5 call $log
   i32.const 0 i32.const 0 i32.store)
 (func (export "flood")
   loop i32.const 0 i32.const 4096 call $log i32.const 1 br_if 0 end))
