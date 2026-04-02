(module
  (func $add (param i32 i32) (result i32)
    local.get 0 local.get 1 i32.add)
  (func (export "call") (param i32) (result i32) (local i32)
    local.get 0 i32.const 1 call $add local.set 1 local.get 1)
  (func (export "countdown") (param i32) (result i32)
    block
      loop
        local.get 0 i32.eqz br_if 1
        local.get 0 i32.const 1 i32.sub local.set 0
        i32.const 1 br_if 0
      end
    end
    local.get 0)
  (func (export "block_value") (result i32)
    block (result i32)
      i32.const 11 i32.const 42 i32.const 1 br_if 0
      drop
    end)
  (func (export "fallthrough") (param i32) (result i32)
    block (result i32)
      i32.const 42 local.get 0 br_if 0
      i32.const 1 i32.add
    end)
  (func (export "nested") (result i32)
    block (result i32)
      i32.const 9
      block
        i32.const 42 i32.const 1 br_if 1 drop
      end
    end)
  (func (export "loop_value") (param i32) (result i32)
    loop (result i32)
      local.get 0 i32.const 1 i32.sub local.set 0
      i32.const 99 local.get 0 br_if 0
    end)
  (func (export "function_branch") (result i32)
    i32.const 42 i32.const 1 br_if 0)
  (func (export "signed") (param i32 i32) (result i32)
    local.get 0 local.get 1 i32.lt_s)
  (func (export "unsigned") (param i32 i32) (result i32)
    local.get 0 local.get 1 i32.lt_u)
  (func (export "infinite")
    loop i32.const 1 br_if 0 end)
  (func $recurse (export "recurse") call $recurse))
