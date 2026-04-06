(module
 (memory (export "memory") 1)
 (global $counter (mut i32) (i32.const 0))
 (func (export "add") (param i32 i32) (result i32) local.get 0 local.get 1 i32.add)
 (func (export "trap") unreachable)
 (func (export "oob") (result i32) i32.const 65535 i32.load)
 (func (export "loop") (loop $forever br $forever))
 (func (export "grow") (result i32) i32.const 2 memory.grow)
 (func (export "state") (result i32)
  global.get $counter i32.const 1 i32.add global.set $counter
  i32.const 0 i32.const 0 i32.load i32.const 1 i32.add i32.store
  global.get $counter i32.const 0 i32.load i32.add)
)
